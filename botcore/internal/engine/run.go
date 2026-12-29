package engine

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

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

// handleEvent 在单协程主循环内串行归约状态，并应用 [Program] 返回的指令。
func (rc *runContext) handleEvent(ctx context.Context, ev Event) {
	if !rc.reduceEvent(ctx, &ev) {
		return
	}
	dirs, err := rc.e.program.Decide(rc.stateView(), ev)
	if err != nil {
		rc.e.logger.Error("engine: program decide failed", "kind", ev.Kind, "err", err)
		return
	}
	for _, d := range dirs {
		rc.applyDirective(ctx, d)
	}
}

// reduceEvent 根据事件类型归约状态；返回 false 表示重复、过期或未知事件应忽略。
func (rc *runContext) reduceEvent(ctx context.Context, ev *Event) bool {
	switch ev.Kind {
	case EventExternal:
		id, newly, err := rc.e.inbox.receive(ctx, ev.Obs)
		if err != nil {
			rc.e.logger.Error("engine: receive observation failed", "endpoint", ev.Obs.EndpointID, "err", err)
			return false
		}
		if !newly {
			return false
		}
		ev.InboxID = id
		return true
	case EventThinkDone:
		if !rc.track.finishThink(ev.ThinkID) {
			return false
		}
		pending := rc.e.inbox.pendingObs()
		if err := rc.e.timeline.commitThink(ctx, pending, ev.Thought, ev.ToolCalls); err != nil {
			rc.e.logger.Error("engine: commit think failed", "err", err)
		} else {
			rc.e.inbox.clearPending()
		}
		if len(ev.ToolCalls) > 0 {
			rc.gateRejects = 0
		}
		return true
	case EventThinkFailed:
		if !rc.track.finishThink(ev.ThinkID) {
			return false
		}
		rc.e.logger.Error("engine: think failed", "bot_id", rc.e.cfg.BotID, "err", ev.Err)
		if err := rc.e.inbox.recordFailure(context.Background(), ev.Err); err != nil {
			rc.e.logger.Warn("engine: record inbox failure failed", "err", err)
		}
		return true
	case EventActionDone, EventActionFailed:
		return rc.reduceActionFinished(ctx, *ev)
	case EventInternal:
		return true
	default:
		return false
	}
}

// reduceActionFinished 结算已完成或失败的动作协程并写入时间线。
func (rc *runContext) reduceActionFinished(ctx context.Context, ev Event) bool {
	if !rc.track.finishAction(ev.CallID) {
		return false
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
	return true
}

// applyDirective 执行 [Program] 返回的单条编排指令。
func (rc *runContext) applyDirective(ctx context.Context, d Directive) {
	switch d.Kind {
	case DirectiveCancelThink:
		rc.track.cancelThink(d.ThinkID)
	case DirectiveCancelAction:
		rc.cancelAndRecordAction(ctx, d.CallID)
	case DirectiveAck:
		if err := rc.e.inbox.markRead(ctx, d.InboxIDs); err != nil {
			rc.e.logger.Warn("engine: mark inbox read failed", "err", err)
		}
	case DirectiveNote:
		if strings.Contains(d.Text, SleepGateMarker) {
			rc.gateRejects++
		}
		if err := rc.e.timeline.appendNote(ctx, d.Text); err != nil {
			rc.e.logger.Error("engine: append note failed", "err", err)
		}
	case DirectiveAct:
		rc.spawnAction(ctx, d.Toolset, ToolCall{ID: d.CallID, Name: d.Tool, Arguments: d.Args})
	case DirectiveThink:
		rc.spawnThink(ctx, d.Model)
	case DirectiveEmit:
		rc.enqueueEvent(Event{Kind: EventInternal, Name: d.EventName, Text: d.Text})
	case DirectiveCompact:
		rc.gateRejects = 0
		if _, m, ok := rc.e.resolveModel(""); ok {
			rc.e.timeline.compact(ctx, m)
		}
	}
}

// cancelAndRecordAction 取消目标动作协程并立刻落盘中断结果，防止挂死工具卡住屏障。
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
	ev := Event{Kind: EventActionFailed, CallID: callID, ToolName: toolName, Result: tr, Err: tr.Content}
	if dirs, err := rc.e.program.Decide(rc.stateView(), ev); err == nil {
		for _, d := range dirs {
			rc.applyDirective(ctx, d)
		}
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

// spawnThink 按 modelName 派生无状态思考协程；并发与否交由 [Program] 决策。
func (rc *runContext) spawnThink(ctx context.Context, modelName string) {
	resolved, model, ok := rc.e.resolveModel(modelName)
	if !ok {
		rc.e.logger.Warn("engine: unknown model requested", "model", modelName)
		return
	}
	req, err := rc.e.timeline.build(ctx, rc.e.inbox.pendingObs(), rc.e.listTools())
	if err != nil {
		rc.e.logger.Error("engine: build think request failed", "err", err)
		return
	}
	thinkCtx, cancel := context.WithCancel(ctx)
	thinkID := rc.track.startThink(resolved, cancel)
	in := thinkWorkerInput{ThinkID: thinkID, ModelName: resolved, Req: req, Model: model, Sink: rc.sink()}
	rc.wg.Add(1)
	go func() {
		defer rc.wg.Done()
		defer cancel()
		runThinkWorker(thinkCtx, in)
	}()
}

// spawnAction 按 toolsetName 或工具名路由并派生无状态动作协程。
func (rc *runContext) spawnAction(ctx context.Context, toolsetName string, call ToolCall) {
	actCtx, cancel := context.WithCancel(ctx)
	rc.track.startAction(call.ID, call.Name, cancel)
	in := actionWorkerInput{Call: call, Toolset: rc.e.resolveToolset(toolsetName, call.Name), Sink: rc.sink()}
	rc.wg.Add(1)
	go func() {
		defer rc.wg.Done()
		defer cancel()
		runActionWorker(actCtx, in)
	}()
}

// stateView 构造传给 [Program.Decide] 的只读状态视图。
func (rc *runContext) stateView() StateView {
	return StateView{
		Now:           time.Now().Format(time.RFC3339),
		BotID:         rc.e.cfg.BotID,
		Thinking:      rc.track.isThinking(),
		ActiveThinks:  rc.track.activeThinks(),
		ActiveActions: rc.track.activeActionCount(),
		UnreadIDs:     rc.e.inbox.unreadIDs(),
		PendingCount:  len(rc.e.inbox.pendingObs()),
		GateRejects:   rc.gateRejects,
	}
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
	// ModelName 是本次调用的模型注册名。
	ModelName string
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
		in.Sink(ctx, Event{Kind: EventThinkFailed, ThinkID: in.ThinkID, Model: in.ModelName, Err: err.Error()})
		return
	}
	in.Sink(ctx, Event{
		Kind:      EventThinkDone,
		ThinkID:   in.ThinkID,
		Model:     in.ModelName,
		Thought:   resp.Content,
		ToolCalls: resp.ToolCalls,
	})
}

// actionWorkerInput 汇总单个独立 A 协程所需输入，不持有 *[Engine] 或 *[runContext]。
type actionWorkerInput struct {
	// Call 是待执行的工具调用。
	Call ToolCall
	// Toolset 是根据指令或工具名解析出的目标工具集。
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
