package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// maxSleepGateRejects 限制休眠门禁连续驳回次数，防止模型反复漏确认导致死循环。
const maxSleepGateRejects = 2

// runContext 是单次 [Engine.Run] 现场装配的运行上下文。
//
// 其中全部可变状态（track、gateRejects）仅在单协程事件循环内读写，退出即销毁。
type runContext struct {
	// e 指向不可变的 [Engine] 实体。
	e *Engine
	// track 对称跟踪本次运行派生的活跃 O/T/A 协程句柄与动作超时。
	track *taskTracker
	// eventCh 汇聚本次运行全部 O/T/A 协程与内部定时/自举事件。
	eventCh chan Event
	// wg 等待本次运行派生的全部 O/T/A 协程退出完毕。
	wg sync.WaitGroup
	// gateRejects 统计本次运行连续触发 [SleepGateMarker] 驳回的次数。
	gateRejects int
}

// newRunContext 为单次运行装配全新的 [runContext]。
func (e *Engine) newRunContext() *runContext {
	return &runContext{
		e:       e,
		track:   newTaskTracker(e.cfg.ActionTimeout),
		eventCh: make(chan Event, 256),
	}
}

// sink 返回仅闭包只写通道的 [EventSink]，避免把 *[Engine] 或 *[runContext] 暴露给并发协程。
func (rc *runContext) sink() EventSink {
	ch := rc.eventCh
	return func(ctx context.Context, ev Event) bool {
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

// run 启动全部事件源协程、动作超时巡检并驱动单协程事件循环，直到 ctx 取消。
func (rc *runContext) run(ctx context.Context) error {
	for id, src := range rc.e.sources {
		if src != nil {
			rc.spawnSource(ctx, id, src)
		}
	}
	defer func() {
		rc.track.cancelAll()
		rc.wg.Wait()
	}()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-rc.eventCh:
			rc.handleEvent(ctx, ev)
		case now := <-ticker.C:
			for _, id := range rc.track.expiredActions(now) {
				rc.handleEvent(ctx, Event{Kind: EventInternal, Name: EventNameActionTimeout, CallID: id})
			}
		}
	}
}

// isIdle 报告当前是否既没有活跃思考也没有活跃动作。
func (rc *runContext) isIdle() bool {
	return !rc.track.isThinking() && rc.track.activeActionCount() == 0
}

// handleEvent 在单协程主循环内按确定性 O/T/A 状态机串行处理每条事件。
func (rc *runContext) handleEvent(ctx context.Context, ev Event) {
	switch ev.Kind {
	case EventExternal:
		rc.handleExternal(ctx, ev)
	case EventThinkDone:
		rc.handleThinkDone(ctx, ev)
	case EventThinkFailed:
		rc.handleThinkFailed(ev)
	case EventActionDone, EventActionFailed:
		rc.handleActionFinished(ctx, ev)
	case EventInternal:
		rc.handleInternal(ctx, ev)
	}
}

// handleExternal 幂等落盘外部观察，并在引擎空闲时唤醒思考。
func (rc *runContext) handleExternal(ctx context.Context, ev Event) {
	id, newly, err := rc.e.inbox.receive(ctx, ev.Obs)
	if err != nil {
		rc.e.logger.Error("engine: receive observation failed", "endpoint", ev.Obs.EndpointID, "err", err)
		return
	}
	if !newly {
		return
	}
	ev.InboxID = id
	if rc.isIdle() {
		rc.spawnThink(ctx)
	}
}

// handleThinkDone 结算思考协程并派发工具调用、执行休眠门禁或触发滚动压缩。
func (rc *runContext) handleThinkDone(ctx context.Context, ev Event) {
	if !rc.track.finishThink(ev.ThinkID) {
		return
	}
	pending := rc.e.inbox.pendingObs()
	if err := rc.e.timeline.commitThink(ctx, pending, ev.Thought, ev.ToolCalls); err != nil {
		rc.e.logger.Error("engine: commit think failed", "err", err)
	} else {
		rc.e.inbox.clearPending()
	}
	if len(ev.ToolCalls) > 0 {
		rc.gateRejects = 0
		for _, tc := range ev.ToolCalls {
			rc.spawnAction(ctx, tc)
		}
		return
	}
	if unread := rc.e.inbox.unreadIDs(); len(unread) > 0 && rc.gateRejects < maxSleepGateRejects {
		rc.gateRejects++
		if err := rc.e.timeline.appendNote(ctx, formatSleepGateNote(unread)); err != nil {
			rc.e.logger.Error("engine: append sleep gate note failed", "err", err)
		}
		rc.spawnThink(ctx)
		return
	}
	if len(rc.e.inbox.pendingObs()) > 0 {
		rc.spawnThink(ctx)
		return
	}
	rc.gateRejects = 0
	rc.e.timeline.compact(ctx, rc.e.model)
}

// formatSleepGateNote 构造提醒模型确认未读事件的休眠门禁提示。
func formatSleepGateNote(unread []int64) string {
	return fmt.Sprintf(
		"%s\nUnread inbox events remain unacknowledged: %v. Call %s with their inbox_id before finishing.",
		SleepGateMarker, unread, ToolInboxMarkRead,
	)
}

// handleThinkFailed 结算失败思考并记录未读事件失败次数。
func (rc *runContext) handleThinkFailed(ev Event) {
	if !rc.track.finishThink(ev.ThinkID) {
		return
	}
	rc.e.logger.Error("engine: think failed", "bot_id", rc.e.cfg.BotID, "err", ev.Err)
	if err := rc.e.inbox.recordFailure(context.Background(), ev.Err); err != nil {
		rc.e.logger.Warn("engine: record inbox failure failed", "err", err)
	}
}

// handleActionFinished 结算已完成或失败的动作协程，全部汇聚后触发下一轮思考。
func (rc *runContext) handleActionFinished(ctx context.Context, ev Event) {
	if !rc.track.finishAction(ev.CallID) {
		return
	}
	tr := ev.Result
	if tr.ToolCallID == "" {
		tr.ToolCallID = ev.CallID
	}
	if tr.Name == "" {
		tr.Name = ev.ToolName
	}
	if ev.Kind == EventActionFailed && tr.Content == "" {
		tr.Content = ev.Err
		tr.IsError = true
	}
	if err := rc.e.timeline.appendToolResult(ctx, tr); err != nil {
		rc.e.logger.Error("engine: append tool result failed", "tool", tr.Name, "err", err)
	}
	if rc.isIdle() {
		rc.spawnThink(ctx)
	}
}

// handleInternal 处理自举 kick 与动作超时事件。
func (rc *runContext) handleInternal(ctx context.Context, ev Event) {
	switch ev.Name {
	case EventNameKick:
		if rc.isIdle() && (len(rc.e.inbox.unreadIDs()) > 0 || len(rc.e.inbox.pendingObs()) > 0) {
			rc.spawnThink(ctx)
		}
	case EventNameActionTimeout:
		if ev.CallID != "" {
			rc.cancelAndRecordAction(ctx, ev.CallID)
		}
	}
}

// cancelAndRecordAction 取消目标动作协程并立刻落盘中断结果，汇聚后继续思考。
func (rc *runContext) cancelAndRecordAction(ctx context.Context, callID string) {
	toolName, ok := rc.track.cancelAction(callID)
	if !ok {
		return
	}
	tr := ToolResult{
		ToolCallID: callID,
		Name:       toolName,
		Content:    "tool interrupted/timed out before completion; side effect may or may not have completed",
		IsError:    true,
	}
	if err := rc.e.timeline.appendToolResult(ctx, tr); err != nil {
		rc.e.logger.Error("engine: append cancelled tool result failed", "call_id", callID, "err", err)
	}
	if rc.isIdle() {
		rc.spawnThink(ctx)
	}
}

// spawnSource 派生单个无状态 O 协程；只传入只写 [EventSink]。
func (rc *runContext) spawnSource(ctx context.Context, id string, src EventSource) {
	srcCtx, cancel := context.WithCancel(ctx)
	rc.track.startSource(id, cancel)
	in := sourceWorkerInput{ID: id, Source: src, Sink: rc.sink(), Logger: rc.e.logger}
	rc.wg.Add(1)
	go func() {
		defer rc.wg.Done()
		defer cancel()
		runSourceWorker(srcCtx, in)
	}()
}

// spawnThink 组装当前只读上下文快照并派生无状态思考协程。
func (rc *runContext) spawnThink(ctx context.Context) {
	req, err := rc.e.timeline.build(ctx, rc.e.inbox.pendingObs(), rc.e.listTools())
	if err != nil {
		rc.e.logger.Error("engine: build think request failed", "err", err)
		return
	}
	thinkCtx, cancel := context.WithCancel(ctx)
	thinkID := rc.track.startThink(cancel)
	in := thinkWorkerInput{ThinkID: thinkID, Req: req, Model: rc.e.model, Sink: rc.sink()}
	rc.wg.Add(1)
	go func() {
		defer rc.wg.Done()
		defer cancel()
		runThinkWorker(thinkCtx, in)
	}()
}

// spawnAction 按工具名路由并派生无状态动作协程。
func (rc *runContext) spawnAction(ctx context.Context, call ToolCall) {
	actCtx, cancel := context.WithCancel(ctx)
	rc.track.startAction(call.ID, call.Name, cancel)
	in := actionWorkerInput{Call: call, Toolset: rc.e.resolveToolset(call.Name), Sink: rc.sink()}
	rc.wg.Add(1)
	go func() {
		defer rc.wg.Done()
		defer cancel()
		runActionWorker(actCtx, in)
	}()
}

// enqueueEvent 非阻塞投递内部事件，避免自投递死锁。
func (rc *runContext) enqueueEvent(ev Event) {
	select {
	case rc.eventCh <- ev:
	default:
		rc.e.logger.Warn("engine: internal event dropped (queue full)", "kind", ev.Kind, "name", ev.Name)
	}
}

// sourceWorkerInput 汇总单个独立 O 协程所需依赖，不持有 *[Engine] 或 *[runContext]。
type sourceWorkerInput struct {
	// ID 是事件源注册名，用于日志定位。
	ID string
	// Source 是独立事件采集源。
	Source EventSource
	// Sink 是回传统一事件的只写投递口。
	Sink EventSink
	// Logger 用于记录事件源非取消退出错误。
	Logger *slog.Logger
}

// runSourceWorker 运行单个无状态 O 协程。
func runSourceWorker(ctx context.Context, in sourceWorkerInput) {
	if err := in.Source.Run(ctx, in.Sink); err != nil && ctx.Err() == nil && in.Logger != nil {
		in.Logger.Warn("engine: event source exited with error", "source", in.ID, "err", err)
	}
}

// thinkWorkerInput 汇总单个独立 T 协程所需快照，不持有 *[Engine] 或 *[runContext]。
type thinkWorkerInput struct {
	// ThinkID 用于主循环丢弃已取消的过期思考结果。
	ThinkID uint64
	// Req 是本轮只读思考上下文快照。
	Req ThinkRequest
	// Model 是无状态推理模型端口。
	Model Model
	// Sink 是回传思考结果的只写投递口。
	Sink EventSink
}

// runThinkWorker 运行单个无状态 T 协程并把结果投回 [EventSink]。
func runThinkWorker(ctx context.Context, in thinkWorkerInput) {
	resp, err := in.Model.Generate(ctx, in.Req)
	if err != nil {
		in.Sink(ctx, Event{Kind: EventThinkFailed, ThinkID: in.ThinkID, Err: err.Error()})
		return
	}
	in.Sink(ctx, Event{
		Kind:      EventThinkDone,
		ThinkID:   in.ThinkID,
		Thought:   resp.Content,
		ToolCalls: resp.ToolCalls,
	})
}

// actionWorkerInput 汇总单个独立 A 协程所需输入，不持有 *[Engine] 或 *[runContext]。
type actionWorkerInput struct {
	// Call 是待执行的工具调用。
	Call ToolCall
	// Toolset 是根据工具名解析出的目标工具集。
	Toolset Toolset
	// Sink 是回传执行结果的只写投递口。
	Sink EventSink
}

// runActionWorker 运行单个无状态 A 协程并把结果投回 [EventSink]。
func runActionWorker(ctx context.Context, in actionWorkerInput) {
	call := in.Call
	if in.Toolset == nil {
		in.Sink(ctx, Event{
			Kind: EventActionDone, CallID: call.ID, ToolName: call.Name,
			Result: ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "no toolset found for tool " + call.Name, IsError: true},
		})
		return
	}
	res, err := in.Toolset.Call(ctx, call)
	if err != nil {
		in.Sink(ctx, Event{
			Kind: EventActionFailed, CallID: call.ID, ToolName: call.Name,
			Result: ToolResult{ToolCallID: call.ID, Name: call.Name, Content: err.Error(), IsError: true},
			Err:    err.Error(),
		})
		return
	}
	res.ToolCallID = call.ID
	if res.Name == "" {
		res.Name = call.Name
	}
	in.Sink(ctx, Event{Kind: EventActionDone, CallID: call.ID, ToolName: call.Name, Result: res})
}
