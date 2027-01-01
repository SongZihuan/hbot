package botcore

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/job"
	"github.com/SongZihuan/hbot/botcore/timeline"
	"github.com/SongZihuan/hbot/botcore/todo"
)

// todoCoordinatorToolset 在根包协调层处理跨领域的 todo__* 工具调用，
// 把 todo__defer 以及 todo__complete / todo__abandon 与 cron 联动收拢到同一处，
// 并在同步返回成功后记录 todo_in / todo_out / cron_schedule 事件。
type todoCoordinatorToolset struct {
	// todo 是单领域待办队列服务。
	todo *todo.Service
	// cron 是定时唤醒调度器；为空时 todo__defer 返回调度器不可用错误且待办保持 pending。
	cron *cron.Manager
	// fgTimeout 是联动清理关联定时时的兜底超时时长。
	fgTimeout time.Duration
	// logger 用于记录清理关联定时失败等非致命警告。
	logger *slog.Logger
	// onTodoCreated 在 todo__create 成功后回调以记录 todo_in 事件。
	onTodoCreated func(storecontract.TodoItem)
	// onTodoOut 在 todo__complete / todo__abandon / todo__defer 成功后回调以记录 todo_out 事件。
	onTodoOut func(storecontract.TodoItem)
	// onCronScheduled 在 todo__defer 成功安排唤醒后回调以记录 cron_schedule 事件。
	onCronScheduled func(storecontract.CronEntry)
}

// ListTools 返回 todo 领域工具并追加由协调层处理的 todo__defer 工具定义。
func (c *todoCoordinatorToolset) ListTools() []llmcontract.ToolSpec {
	base := c.todo.ListTools()
	out := make([]llmcontract.ToolSpec, 0, len(base)+1)
	out = append(out, base...)
	out = append(out, todoDeferSpec())
	return out
}

// todoDeferSpec 返回由协调层注册的 todo__defer 工具定义；超时策略由上层统一补齐。
func todoDeferSpec() llmcontract.ToolSpec {
	return llmcontract.ToolSpec{
		Name:        todo.ToolDefer,
		Description: "Defer a pending todo item to a future cron wakeup (provide after duration or at RFC3339). The item stays pending if scheduling fails.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to defer"},"after":{"type":"string","description":"Relative Go duration (e.g. 30m, 2h)"},"at":{"type":"string","description":"Absolute RFC3339 timestamp"},"reason":{"type":"string","description":"Reminder reason surfaced when woken up"}},"required":["id"]}`),
	}
}

// Call 协调 todo__defer 与 todo__complete / todo__abandon，其余 todo__* 工具直接委托给 [todo.Service]。
func (c *todoCoordinatorToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case todo.ToolDefer:
		return c.handleDefer(ctx, call), nil
	case todo.ToolCreate:
		res, err := c.todo.Call(ctx, call)
		if err == nil && !res.IsError && c.onTodoCreated != nil {
			var item storecontract.TodoItem
			if json.Unmarshal([]byte(res.Content), &item) == nil && item.ID != "" {
				c.onTodoCreated(item)
			}
		}
		return res, err
	case todo.ToolComplete, todo.ToolAbandon:
		res, err := c.todo.Call(ctx, call)
		if err == nil && !res.IsError {
			var item storecontract.TodoItem
			if json.Unmarshal([]byte(res.Content), &item) == nil && item.ID != "" {
				if c.onTodoOut != nil {
					c.onTodoOut(item)
				}
				c.cancelLinkedCrons(ctx, item.ID)
			}
		}
		return res, err
	default:
		return c.todo.Call(ctx, call)
	}
}

// handleDefer 先让 todo 校验待办，再让 cron 安排唤醒，最后让 todo 标记为 deferred；
// 标记失败时撤回已安排的定时唤醒。
func (c *todoCoordinatorToolset) handleDefer(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID     string `json:"id"`
		After  string `json:"after"`
		At     string `json:"at"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	if strings.TrimSpace(args.ID) == "" {
		return toolErrResult(call, "id is required")
	}
	if strings.TrimSpace(args.After) == "" && strings.TrimSpace(args.At) == "" {
		return toolErrResult(call, "either after or at is required")
	}
	item, err := c.todo.PrepareDefer(ctx, args.ID)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if c.cron == nil {
		return toolErrResult(call, "defer scheduler unavailable; todo remains pending")
	}
	entry, err := c.cron.DeferTodo(ctx, cron.DeferInput{
		Todo:   item,
		After:  strings.TrimSpace(args.After),
		At:     strings.TrimSpace(args.At),
		Reason: strings.TrimSpace(args.Reason),
	})
	if err != nil {
		return toolErrResult(call, fmt.Sprintf("defer schedule failed (todo remains pending): %v", err))
	}
	if c.onCronScheduled != nil {
		c.onCronScheduled(entry)
	}
	schedRaw, _ := json.Marshal(entry)
	resolved, err := c.todo.MarkDeferred(ctx, item.ID, args.Reason, string(schedRaw))
	if err != nil {
		// 定时已安排但待办仍为 pending，撤回定时，避免到点后又生成一条重复待办。
		cancelled := c.cron.CancelDeferredTodo(ctx, item.ID)
		if cancelled {
			return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending, scheduled wakeup cancelled): %v", err))
		}
		return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending; scheduled wakeup could not be confirmed cancelled and may still fire, do not schedule another wakeup for this todo): %v", err))
	}
	if c.onTodoOut != nil {
		c.onTodoOut(resolved)
	}
	return toolJSONResult(call, resolved)
}

// cancelLinkedCrons 在待办办完或放弃后尽力清理绑定到该待办的未触发定时，不影响独立调度的定时。
func (c *todoCoordinatorToolset) cancelLinkedCrons(ctx context.Context, todoID string) {
	if c.cron == nil {
		return
	}
	// 待办状态已经提交，清理不受本次工具调用的超时或突发中断影响。
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.fgTimeout)
	defer cancel()
	if _, err := c.cron.CancelByTodo(cleanCtx, todoID); err != nil {
		c.logger.Warn("botcore: cancel linked crons failed", "todo_id", todoID, "err", err)
	}
}

// cronCoordinatorToolset 包装 [cron.Manager] 工具集，在 cron__schedule 成功后记录 cron_schedule 事件。
type cronCoordinatorToolset struct {
	// cron 是定时唤醒调度器。
	cron *cron.Manager
	// onScheduled 在 cron__schedule 成功后回调。
	onScheduled func(storecontract.CronEntry)
}

// ListTools 返回 cron 领域工具定义。
func (c *cronCoordinatorToolset) ListTools() []llmcontract.ToolSpec {
	return c.cron.ListTools()
}

// Call 转发 cron 工具调用并在 cron__schedule 成功时回调记录事件。
func (c *cronCoordinatorToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := c.cron.Call(ctx, call)
	if err == nil && !res.IsError && call.Name == cron.ToolSchedule && c.onScheduled != nil {
		var entry storecontract.CronEntry
		if json.Unmarshal([]byte(res.Content), &entry) == nil && entry.ID != "" {
			c.onScheduled(entry)
		}
	}
	return res, err
}

// jobCoordinatorToolset 包装 [job.Manager] 工具集，在 job__cancel 成功后记录 job_status 事件。
type jobCoordinatorToolset struct {
	// jobs 是后台任务管理器。
	jobs *job.Manager
	// onJobStatus 在 job__cancel 成功后回调。
	onJobStatus func(storecontract.Job)
}

// ListTools 返回 job 领域工具定义。
func (c *jobCoordinatorToolset) ListTools() []llmcontract.ToolSpec {
	return c.jobs.ListTools()
}

// Call 转发 job 工具调用并在 job__cancel 成功时回调记录事件。
func (c *jobCoordinatorToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := c.jobs.Call(ctx, call)
	if err == nil && !res.IsError && call.Name == job.ToolCancel && c.onJobStatus != nil {
		var j storecontract.Job
		if json.Unmarshal([]byte(res.Content), &j) == nil && j.ID != "" {
			c.onJobStatus(j)
		}
	}
	return res, err
}

// buildThinkRequest 先从 memory 读取快照，再交给 timeline 组装存储消息，并转换为模型请求。
func (r *runner) buildThinkRequest(ctx context.Context, pending []storecontract.TodoItem, reminded map[string]struct{}) (llmcontract.ThinkRequest, error) {
	var memSnap string
	if r.memory != nil {
		memSnap = r.memory.ContextSnapshot(ctx)
	}
	built, err := r.timeline.Build(ctx, timeline.BuildInput{
		Pending:        pending,
		Reminded:       reminded,
		MemorySnapshot: memSnap,
	})
	if err != nil {
		return llmcontract.ThinkRequest{}, err
	}
	return llmcontract.ThinkRequest{
		System:   built.System,
		Messages: storeMessagesToLLM(built.Messages),
		Tools:    r.listTools(),
	}, nil
}

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造业务错误工具结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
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

// executeTool 按工具前后台超时策略与突发思考信号执行单个工具调用，并补齐配对字段 tool_call_id 与 name。
func (r *runner) executeTool(ctx context.Context, call llmcontract.ToolCall, urgentCh <-chan struct{}) job.ExecOutcome {
	ts, spec, ok := r.resolveTool(call.Name)
	if !ok {
		return job.ExecOutcome{
			Result: toolErrResult(call, "no toolset found for tool "+call.Name),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	policy, err := r.effectiveToolPolicy(spec)
	if err != nil {
		return job.ExecOutcome{
			Result: toolErrResult(call, err.Error()),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	return r.jobs.Execute(ctx, job.ExecInput{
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
func (r *runner) observationSink() mcpcontract.ObservationSink {
	return func(ctx context.Context, obs mcpcontract.Observation) bool {
		if ctx.Err() != nil {
			return false
		}
		item, newly, err := r.todo.EnqueueObservation(ctx, mcpObservationToStore(obs))
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			r.logger.Error("botcore: enqueue observation failed", "endpoint", obs.EndpointID, "event_id", obs.EventID, "err", err)
			return true
		}
		if newly {
			r.notePendingTodos([]storecontract.TodoItem{item})
			r.signalWake()
		}
		return true
	}
}
