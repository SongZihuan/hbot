package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/job"
	"github.com/SongZihuan/hbot/botcore/timeline"
)

const (
	// defaultMaxBackgroundJobs 是未配置 MaxBackgroundJobs 时的默认并发后台任务上限。
	defaultMaxBackgroundJobs = 8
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
	e.jobs.ResetForRun(ctx)
	defer e.jobs.Shutdown()
	if err := e.startupRecover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	stopSources := e.startSources(ctx)
	defer stopSources()

	var failCount int
	var compactedIdle bool
	var prevWoken map[string]struct{}
	for ctx.Err() == nil {
		e.drainWake()
		pending, err := e.loadPending(ctx)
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
			prevWoken = nil
			if !compactedIdle {
				for _, summary := range e.timeline.Compact(ctx, e.model) {
					e.emitCompact(summary)
				}
				compactedIdle = true
			}
			e.waitWake(ctx)
			continue
		}
		compactedIdle = false
		reminded := unhandledTodoIDs(pending, prevWoken)
		if err := e.runStep(ctx, pending, reminded); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			failCount++
			e.logger.Error("engine: step failed (pending todos retained)", "bot_id", e.cfg.BotID, "err", err)
			waitBackoff(ctx, e.backoffDuration(failCount))
			continue
		}
		prevWoken = wokenTodoIDs(pending)
		failCount = 0
	}
	return nil
}

// startupRecover 在主循环启动前恢复中断后台任务并预加载持久化待办队列。
func (e *Engine) startupRecover(ctx context.Context) error {
	interrupted, err := e.jobs.RecoverInterrupted(ctx)
	for _, j := range interrupted {
		e.emitJob(j)
	}
	e.jobs.EndRecovery()
	if err != nil {
		return err
	}
	if _, err := e.todo.ListPending(ctx); err != nil {
		return fmt.Errorf("engine: load pending todos: %w", err)
	}
	return nil
}

// startSources 启动全部已注册后台事件源及引擎内定时调度协程，并返回取消并等待其退出的收尾函数。
func (e *Engine) startSources(ctx context.Context) func() {
	srcCtx, cancelSources := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-srcCtx.Done():
				return
			case <-e.domainWakeCh:
				e.signalWake()
			}
		}
	}()
	go func() {
		defer wg.Done()
		e.cron.Run(srcCtx)
	}()
	for id, src := range e.sources {
		if src == nil {
			continue
		}
		wg.Add(1)
		go func(sourceID string, source mcpcontract.EventSource) {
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
// 参数：
//   - pending：本轮从存储读取的活跃待办列表。
//   - reminded：上一轮已唤醒但仍未处理、本轮需附带明确提醒的待办 ID 集合。
//
// 时间线持久化失败时立即返回，不执行对应工具，也不追加无法配对的工具结果。
func (e *Engine) runStep(ctx context.Context, pending []storecontract.TodoItem, reminded map[string]struct{}) error {
	req, err := e.buildThinkRequest(ctx, pending, reminded)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.RoundID = e.beginRound()
	e.emitSystemPrompt(req.System)
	e.emitRoundMessages(req.Messages)
	started := time.Now()
	resp, err := e.model.Generate(ctx, req)
	if err != nil {
		return fmt.Errorf("model generate: %w", err)
	}
	if resp == nil {
		return nil
	}
	e.emitThink(resp, started)
	assistantMsg := llmMessageToStore(llmcontract.Message{
		Role:      llmcontract.RoleAssistant,
		Content:   resp.Content,
		ToolCalls: resp.ToolCalls,
		CreatedAt: time.Now().UTC(),
	})
	if err := e.timeline.CommitThink(ctx, pending, assistantMsg); err != nil {
		return fmt.Errorf("commit think: %w", err)
	}
	e.commitRoundMessages(req.Messages)
	if len(resp.ToolCalls) == 0 {
		return nil
	}
	return e.runToolCalls(ctx, resp.ToolCalls)
}

// wokenTodoIDs 收集本轮实际展示给模型的待办 ID 集合（最多 [timeline.MaxPromptTodos] 条）。
//
// 供主循环在下一轮结束检查时识别哪些被唤醒的待办仍既未完成也未挂 cron 延后。
func wokenTodoIDs(pending []storecontract.TodoItem) map[string]struct{} {
	limit := min(len(pending), timeline.MaxPromptTodos)
	if limit == 0 {
		return nil
	}
	ids := make(map[string]struct{}, limit)
	for _, item := range pending[:limit] {
		ids[item.ID] = struct{}{}
	}
	return ids
}

// unhandledTodoIDs 筛选上一轮已唤醒且当前仍处于 pending 状态的待办 ID 集合。
//
// 这类待办不会被扣留、丢弃或转死信，而是在下一轮上下文中附带明确提醒。
func unhandledTodoIDs(pending []storecontract.TodoItem, prevWoken map[string]struct{}) map[string]struct{} {
	if len(prevWoken) == 0 || len(pending) == 0 {
		return nil
	}
	var out map[string]struct{}
	for _, item := range pending {
		if _, ok := prevWoken[item.ID]; !ok {
			continue
		}
		if out == nil {
			out = make(map[string]struct{})
		}
		out[item.ID] = struct{}{}
	}
	return out
}

// runToolCalls 在同一助手步内串行执行工具调用；一旦收到新事件触发突发思考，
// 剩余未执行调用全部写入配对的未执行结果后立即返回思考。
func (e *Engine) runToolCalls(ctx context.Context, calls []llmcontract.ToolCall) error {
	urgentCh, stopUrgent := e.beginForegroundTools()
	defer stopUrgent()

	urgentTriggered := false
	var skippedIDs []string
	for _, tc := range calls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var res llmcontract.ToolResult
		e.emitToolCall(tc)
		toolStarted := time.Now()
		skipped := urgentTriggered || job.HasUrgentSignal(urgentCh)
		if skipped {
			urgentTriggered = true
			skippedIDs = append(skippedIDs, tc.ID)
			res = job.SkippedToolResult(tc)
		} else {
			e.emitToolStart(tc)
			out := e.executeTool(ctx, tc, urgentCh)
			res = out.Result
			if out.Urgent {
				urgentTriggered = true
			}
			e.emitToolDone(tc, res, toolStarted)
		}
		if skipped {
			e.emitToolResult(tc, res)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		toolMsg := llmMessageToStore(llmcontract.Message{
			Role:       llmcontract.RoleTool,
			ToolResult: &res,
			CreatedAt:  time.Now().UTC(),
		})
		if err := e.timeline.AppendToolResult(ctx, toolMsg); err != nil {
			return fmt.Errorf("append tool result (%s): %w", tc.Name, err)
		}
	}
	if urgentTriggered {
		e.emitUrgent(skippedIDs)
	}
	return nil
}

// executeTool 按工具前后台超时策略与突发思考信号执行单个工具调用，并补齐配对字段 tool_call_id 与 name。
func (e *Engine) executeTool(ctx context.Context, call llmcontract.ToolCall, urgentCh <-chan struct{}) job.ExecOutcome {
	ts, spec, ok := e.resolveTool(call.Name)
	if !ok {
		return job.ExecOutcome{
			Result: toolErrResult(call, "no toolset found for tool "+call.Name),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	policy, err := e.effectiveToolPolicy(spec)
	if err != nil {
		return job.ExecOutcome{
			Result: toolErrResult(call, err.Error()),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	return e.jobs.Execute(ctx, job.ExecInput{
		Call:     call,
		Spec:     spec,
		Invoke:   ts.Call,
		Policy:   policy,
		UrgentCh: urgentCh,
	})
}

// observationSink 返回供后台事件源使用的写入回调。
//
// 仅在持久化入队成功后才补记 todo_in 并向容量为 1 的 wakeCh 非阻塞发信号，避免丢失新待办。
func (e *Engine) observationSink() mcpcontract.ObservationSink {
	return func(ctx context.Context, obs mcpcontract.Observation) bool {
		if ctx.Err() != nil {
			return false
		}
		item, newly, err := e.todo.EnqueueObservation(ctx, mcpObservationToStore(obs))
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			e.logger.Error("engine: enqueue observation failed", "endpoint", obs.EndpointID, "event_id", obs.EventID, "err", err)
			return true
		}
		if newly {
			e.notePendingTodos([]storecontract.TodoItem{item})
			e.signalWake()
		}
		return true
	}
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
