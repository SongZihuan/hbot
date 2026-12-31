package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// eventQueueSize 定义单次运行统一事件通道的缓冲容量。
const eventQueueSize = 256

// maxSleepGateRejects 限制休眠门禁连续驳回次数，防止模型反复漏确认导致死循环。
const maxSleepGateRejects = 2

// initLoop 为本次 [Engine.Run] 初始化事件循环专属的临时调度态。
func (e *Engine) initLoop() {
	e.track = newTaskTracker(e.cfg.ActionTimeout)
	e.eventCh = make(chan Event, eventQueueSize)
	e.gateRejects = 0
}

// shutdownLoop 取消并等待全部派生 O/T/A 协程退出，然后清空运行期调度态。
func (e *Engine) shutdownLoop() {
	if e.track != nil {
		e.track.cancelAll()
	}
	e.wg.Wait()
	e.track = nil
	e.eventCh = nil
	e.gateRejects = 0
}

// sink 返回仅闭包只写通道的 [EventSink]，避免把 *[Engine] 暴露给并发协程。
func (e *Engine) sink() EventSink {
	ch := e.eventCh
	return func(ctx context.Context, ev Event) bool {
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

// runLoop 启动全部事件源协程、动作超时巡检并驱动单协程事件循环，直到 ctx 取消。
func (e *Engine) runLoop(ctx context.Context) error {
	e.inbox.reset()
	if n, err := e.inbox.loadUnread(ctx); err != nil {
		e.logger.Warn("engine: load unread inbox failed", "err", err)
	} else if n > 0 {
		e.enqueueEvent(Event{Kind: EventInternal, Name: EventNameKick})
	}

	for id, src := range e.sources {
		if src != nil {
			e.spawnSource(ctx, id, src)
		}
	}

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-e.eventCh:
			e.handleEvent(ctx, ev)
		case now := <-ticker.C:
			for _, id := range e.track.expiredActions(now) {
				e.handleEvent(ctx, Event{Kind: EventInternal, Name: EventNameActionTimeout, CallID: id})
			}
		}
	}
}

// isIdle 报告当前是否既没有活跃思考也没有活跃动作。
func (e *Engine) isIdle() bool {
	return !e.track.isThinking() && e.track.activeActionCount() == 0
}

// handleEvent 在单协程主循环内按确定性 O/T/A 状态机串行处理每条事件。
func (e *Engine) handleEvent(ctx context.Context, ev Event) {
	switch ev.Kind {
	case EventExternal:
		e.handleExternal(ctx, ev)
	case EventThinkDone:
		e.handleThinkDone(ctx, ev)
	case EventThinkFailed:
		e.handleThinkFailed(ev)
	case EventActionDone, EventActionFailed:
		e.handleActionFinished(ctx, ev)
	case EventInternal:
		e.handleInternal(ctx, ev)
	}
}

// handleExternal 幂等落盘外部观察，并在引擎空闲时唤醒思考。
func (e *Engine) handleExternal(ctx context.Context, ev Event) {
	id, newly, err := e.inbox.receive(ctx, ev.Obs)
	if err != nil {
		e.logger.Error("engine: receive observation failed", "endpoint", ev.Obs.EndpointID, "err", err)
		return
	}
	if !newly {
		return
	}
	ev.InboxID = id
	if e.isIdle() {
		e.spawnThink(ctx)
	}
}

// handleThinkDone 结算思考协程并派发工具调用、执行休眠门禁或触发滚动压缩。
func (e *Engine) handleThinkDone(ctx context.Context, ev Event) {
	if !e.track.finishThink(ev.ThinkID) {
		return
	}
	pending := e.inbox.pendingObs()
	if err := e.timeline.commitThink(ctx, pending, ev.Thought, ev.ToolCalls); err != nil {
		e.logger.Error("engine: commit think failed", "err", err)
	} else {
		e.inbox.clearPending()
	}
	if len(ev.ToolCalls) > 0 {
		e.gateRejects = 0
		for _, tc := range ev.ToolCalls {
			e.spawnAction(ctx, tc)
		}
		return
	}
	if unread := e.inbox.unreadIDs(); len(unread) > 0 && e.gateRejects < maxSleepGateRejects {
		e.gateRejects++
		if err := e.timeline.appendNote(ctx, formatSleepGateNote(unread)); err != nil {
			e.logger.Error("engine: append sleep gate note failed", "err", err)
		}
		e.spawnThink(ctx)
		return
	}
	if len(e.inbox.pendingObs()) > 0 {
		e.spawnThink(ctx)
		return
	}
	e.gateRejects = 0
	e.timeline.compact(ctx, e.model)
}

// formatSleepGateNote 构造提醒模型确认未读事件的休眠门禁提示。
func formatSleepGateNote(unread []int64) string {
	return fmt.Sprintf(
		"%s\nUnread inbox events remain unacknowledged: %v. Call %s with their inbox_id before finishing.",
		SleepGateMarker, unread, ToolInboxMarkRead,
	)
}

// handleThinkFailed 结算失败思考并记录未读事件失败次数。
func (e *Engine) handleThinkFailed(ev Event) {
	if !e.track.finishThink(ev.ThinkID) {
		return
	}
	e.logger.Error("engine: think failed", "bot_id", e.cfg.BotID, "err", ev.Err)
	if err := e.inbox.recordFailure(context.Background(), ev.Err); err != nil {
		e.logger.Warn("engine: record inbox failure failed", "err", err)
	}
}

// handleActionFinished 结算已完成或失败的动作协程，全部汇聚后触发下一轮思考。
func (e *Engine) handleActionFinished(ctx context.Context, ev Event) {
	if !e.track.finishAction(ev.CallID) {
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
	if err := e.timeline.appendToolResult(ctx, tr); err != nil {
		e.logger.Error("engine: append tool result failed", "tool", tr.Name, "err", err)
	}
	if e.isIdle() {
		e.spawnThink(ctx)
	}
}

// handleInternal 处理自举 kick 与动作超时事件。
func (e *Engine) handleInternal(ctx context.Context, ev Event) {
	switch ev.Name {
	case EventNameKick:
		if e.isIdle() && (len(e.inbox.unreadIDs()) > 0 || len(e.inbox.pendingObs()) > 0) {
			e.spawnThink(ctx)
		}
	case EventNameActionTimeout:
		if ev.CallID != "" {
			e.cancelAndRecordAction(ctx, ev.CallID)
		}
	}
}

// cancelAndRecordAction 取消目标动作协程并立刻落盘中断结果，汇聚后继续思考。
func (e *Engine) cancelAndRecordAction(ctx context.Context, callID string) {
	toolName, ok := e.track.cancelAction(callID)
	if !ok {
		return
	}
	tr := ToolResult{
		ToolCallID: callID,
		Name:       toolName,
		Content:    "tool interrupted/timed out before completion; side effect may or may not have completed",
		IsError:    true,
	}
	if err := e.timeline.appendToolResult(ctx, tr); err != nil {
		e.logger.Error("engine: append cancelled tool result failed", "call_id", callID, "err", err)
	}
	if e.isIdle() {
		e.spawnThink(ctx)
	}
}

// spawnSource 派生单个无状态 O 协程；只传入只写 [EventSink]。
func (e *Engine) spawnSource(ctx context.Context, id string, src EventSource) {
	srcCtx, cancel := context.WithCancel(ctx)
	e.track.startSource(id, cancel)
	in := sourceWorkerInput{ID: id, Source: src, Sink: e.sink(), Logger: e.logger}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		runSourceWorker(srcCtx, in)
	}()
}

// spawnThink 组装当前只读上下文快照并派生无状态思考协程。
func (e *Engine) spawnThink(ctx context.Context) {
	req, err := e.timeline.build(ctx, e.inbox.pendingObs(), e.listTools())
	if err != nil {
		e.logger.Error("engine: build think request failed", "err", err)
		return
	}
	thinkCtx, cancel := context.WithCancel(ctx)
	thinkID := e.track.startThink(cancel)
	in := thinkWorkerInput{ThinkID: thinkID, Req: req, Model: e.model, Sink: e.sink()}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		runThinkWorker(thinkCtx, in)
	}()
}

// spawnAction 按工具名路由并派生无状态动作协程。
func (e *Engine) spawnAction(ctx context.Context, call ToolCall) {
	actCtx, cancel := context.WithCancel(ctx)
	e.track.startAction(call.ID, call.Name, cancel)
	in := actionWorkerInput{Call: call, Toolset: e.resolveToolset(call.Name), Sink: e.sink()}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		runActionWorker(actCtx, in)
	}()
}

// enqueueEvent 非阻塞投递内部事件，避免自投递死锁。
func (e *Engine) enqueueEvent(ev Event) {
	select {
	case e.eventCh <- ev:
	default:
		e.logger.Warn("engine: internal event dropped (queue full)", "kind", ev.Kind, "name", ev.Name)
	}
}

// sourceWorkerInput 汇总单个独立 O 协程所需依赖，不持有 *[Engine]。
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

// thinkWorkerInput 汇总单个独立 T 协程所需快照，不持有 *[Engine]。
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

// actionWorkerInput 汇总单个独立 A 协程所需输入，不持有 *[Engine]。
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
