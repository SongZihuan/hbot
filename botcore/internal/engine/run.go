package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// toolClockSchedule 是过渡期推迟待办调用的外部时钟工具限定名。
	toolClockSchedule = "clock__schedule"
	// defaultRetryBackoff 是未配置 RetryBackoff 时的基础失败退避时长。
	defaultRetryBackoff = time.Second
	// maxBackoffShift 限制指数退避移位上限（最高 16 倍基础退避）。
	maxBackoffShift = 4
)

// runLoop 恢复全部持久化待办、启动后台事件源，并驱动同步常驻主循环直至 ctx 取消。
//
// 唤醒顺序固定为 drainWake -> listPending -> 为空时 waitWake；
// 后台事件源必须先写持久化待办队列再发 wakeCh 信号，因此检查与睡眠之间不会丢失唤醒。
func (e *Engine) runLoop(ctx context.Context) error {
	e.jobs.resetForRun(ctx)
	defer e.jobs.shutdown()
	if err := e.jobs.recoverInterrupted(ctx); err != nil {
		e.jobs.endRecovery()
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	e.jobs.endRecovery()
	if _, err := e.todo.listPending(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("engine: load pending todos: %w", err)
	}

	stopSources := e.startSources(ctx)
	defer stopSources()

	var failCount int
	var compactedIdle bool
	for ctx.Err() == nil {
		e.drainWake()
		pending, err := e.todo.listPending(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			failCount++
			e.logger.Error("engine: list pending todos failed", "bot_id", e.cfg.BotID, "err", err)
			waitBackoff(ctx, e.backoffDuration(failCount))
			continue
		}
		if len(pending) == 0 {
			failCount = 0
			if !compactedIdle {
				e.timeline.compact(ctx, e.model)
				compactedIdle = true
			}
			e.waitWake(ctx)
			continue
		}
		compactedIdle = false
		if err := e.runStep(ctx, pending); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			failCount++
			e.logger.Error("engine: step failed (pending todos retained)", "bot_id", e.cfg.BotID, "err", err)
			waitBackoff(ctx, e.backoffDuration(failCount))
			continue
		}
		failCount = 0
	}
	return nil
}

// startSources 启动全部已注册后台事件源，并返回取消并等待其退出的收尾函数。
func (e *Engine) startSources(ctx context.Context) func() {
	srcCtx, cancelSources := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for id, src := range e.sources {
		if src == nil {
			continue
		}
		wg.Add(1)
		go func(sourceID string, source EventSource) {
			defer wg.Done()
			if err := source.Run(srcCtx, e.observationSink()); err != nil && srcCtx.Err() == nil {
				e.logger.Warn("engine: event source exited with error", "source", sourceID, "err", err)
			}
		}(id, src)
	}
	return func() {
		cancelSources()
		wg.Wait()
	}
}

// runStep 同步执行一次思考，持久化助手消息后按序串行执行工具并落盘结果。
//
// 时间线持久化失败时立即返回，不执行对应工具，也不追加无法配对的工具结果。
func (e *Engine) runStep(ctx context.Context, pending []TodoItem) error {
	req, err := e.timeline.build(ctx, pending, e.listTools())
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := e.model.Generate(ctx, req)
	if err != nil {
		return fmt.Errorf("model generate: %w", err)
	}
	if resp == nil {
		return nil
	}
	if err := e.timeline.commitThink(ctx, pending, resp.Content, resp.ToolCalls); err != nil {
		return fmt.Errorf("commit think: %w", err)
	}
	if len(resp.ToolCalls) == 0 {
		return nil
	}
	return e.runToolCalls(ctx, resp.ToolCalls)
}

// runToolCalls 在同一助手步内串行执行工具调用；一旦收到新事件触发突发思考，
// 剩余未执行调用全部写入配对的未执行结果后立即返回思考。
func (e *Engine) runToolCalls(ctx context.Context, calls []ToolCall) error {
	urgentCh, stopUrgent := e.beginForegroundTools()
	defer stopUrgent()

	urgentTriggered := false
	for _, tc := range calls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var res ToolResult
		if urgentTriggered || hasUrgentSignal(urgentCh) {
			urgentTriggered = true
			res = skippedToolResult(tc)
		} else {
			out := e.executeTool(ctx, tc, urgentCh)
			res = out.result
			if out.urgent {
				urgentTriggered = true
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := e.timeline.appendToolResult(ctx, res); err != nil {
			return fmt.Errorf("append tool result (%s): %w", tc.Name, err)
		}
	}
	return nil
}

// executeTool 按工具前后台超时策略与突发思考信号执行单个工具调用，并补齐配对字段 tool_call_id 与 name。
func (e *Engine) executeTool(ctx context.Context, call ToolCall, urgentCh <-chan struct{}) execOutcome {
	ts, spec, ok := e.resolveTool(call.Name)
	if !ok {
		return execOutcome{
			result: toolErrResult(call, "no toolset found for tool "+call.Name),
			urgent: hasUrgentSignal(urgentCh),
		}
	}
	policy, err := e.effectiveToolPolicy(spec)
	if err != nil {
		return execOutcome{
			result: toolErrResult(call, err.Error()),
			urgent: hasUrgentSignal(urgentCh),
		}
	}
	return e.jobs.executeTool(ctx, toolExecInput{
		call:     call,
		toolset:  ts,
		policy:   policy,
		urgentCh: urgentCh,
	})
}

// observationSink 返回供后台事件源使用的写入回调。
//
// 仅在持久化入队成功后才向容量为 1 的 wakeCh 非阻塞发信号，避免丢失新待办。
func (e *Engine) observationSink() ObservationSink {
	return func(ctx context.Context, obs Observation) bool {
		if ctx.Err() != nil {
			return false
		}
		_, newly, err := e.todo.enqueueObservation(ctx, obs)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			e.logger.Error("engine: enqueue observation failed", "endpoint", obs.EndpointID, "event_id", obs.EventID, "err", err)
			return true
		}
		if newly {
			e.signalWake()
		}
		return true
	}
}

// deferViaClock 在 cron 并入引擎前，经现有 clock__schedule 工具安排未来唤醒。
func (e *Engine) deferViaClock(ctx context.Context, in deferScheduleInput) (string, error) {
	ts := e.resolveToolset(toolClockSchedule)
	if ts == nil {
		return "", fmt.Errorf("%s tool not registered", toolClockSchedule)
	}
	reason := in.Reason
	if reason == "" {
		reason = in.Todo.Title
	}
	payloadRaw, err := json.Marshal(map[string]string{
		"deferred_todo_id": in.Todo.ID,
		"title":            in.Todo.Title,
		"detail":           in.Todo.Detail,
		"source":           in.Todo.Source,
		"reason":           reason,
	})
	if err != nil {
		return "", err
	}
	argsRaw, err := json.Marshal(map[string]string{
		"id":      deferAlarmID(in.Todo.ID),
		"after":   in.After,
		"at":      in.At,
		"reason":  reason,
		"payload": string(payloadRaw),
	})
	if err != nil {
		return "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, e.cfg.ActionTimeout)
	defer cancel()
	res, err := ts.Call(callCtx, ToolCall{
		ID:        "defer-" + in.Todo.ID,
		Name:      toolClockSchedule,
		Arguments: argsRaw,
	})
	if err != nil {
		return "", err
	}
	if res.IsError {
		return "", errors.New(res.Content)
	}
	return res.Content, nil
}

// beginForegroundTools 登记前台工具执行阶段，返回突发思考广播通道与收尾注销函数。
func (e *Engine) beginForegroundTools() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	e.urgentMu.Lock()
	e.urgentCh = ch
	e.urgentMu.Unlock()
	return ch, func() {
		e.urgentMu.Lock()
		if e.urgentCh == ch {
			e.urgentCh = nil
		}
		e.urgentMu.Unlock()
	}
}

// signalWake 向容量为 1 的唤醒通道非阻塞投递信号；若当前有前台工具在执行，
// 同时关闭突发思考广播通道触发转后台或取消，不消费 wakeCh。
func (e *Engine) signalWake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
	e.urgentMu.Lock()
	ch := e.urgentCh
	e.urgentCh = nil
	e.urgentMu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// drainWake 排空唤醒通道中已有的旧信号，供主循环重新扫描持久化队列前调用。
func (e *Engine) drainWake() {
	select {
	case <-e.wakeCh:
	default:
	}
}

// waitWake 在队列为空时阻塞等待新待办唤醒或进程退出，不忙轮询。
func (e *Engine) waitWake(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-e.wakeCh:
	}
}

// backoffDuration 按连续失败次数计算简单的有界指数退避时长。
func (e *Engine) backoffDuration(failCount int) time.Duration {
	shift := failCount - 1
	if shift < 0 {
		shift = 0
	}
	if shift > maxBackoffShift {
		shift = maxBackoffShift
	}
	return e.cfg.RetryBackoff * (1 << shift)
}

// waitBackoff 阻塞等待退避时长或响应 ctx 取消。
func waitBackoff(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// deferAlarmPrefix 是推迟待办所用定时闹钟 ID 的固定前缀。
const deferAlarmPrefix = "defer-todo-"

// deferAlarmID 返回某条待办推迟时使用的确定性闹钟 ID，便于标记失败时撤回或重试时覆盖同一闹钟。
func deferAlarmID(todoID string) string {
	return deferAlarmPrefix + todoID
}

// cancelDeferredAlarm 尽力撤回推迟待办时安排的闹钟；撤回失败只记警告日志，并返回是否确认撤回成功。
func (e *Engine) cancelDeferredAlarm(ctx context.Context, todoID string) bool {
	ts := e.resolveToolset("clock__cancel")
	if ts == nil {
		e.logger.Warn("engine: clock__cancel tool not registered; deferred alarm may fire again", "todo_id", todoID)
		return false
	}
	argsRaw, err := json.Marshal(map[string]string{"id": deferAlarmID(todoID)})
	if err != nil {
		return false
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.cfg.ActionTimeout)
	defer cancel()
	res, err := ts.Call(callCtx, ToolCall{ID: "defer-cancel-" + todoID, Name: "clock__cancel", Arguments: argsRaw})
	if err != nil || res.IsError {
		e.logger.Warn("engine: cancel deferred alarm failed", "todo_id", todoID, "err", err, "result", res.Content)
		return false
	}
	return true
}
