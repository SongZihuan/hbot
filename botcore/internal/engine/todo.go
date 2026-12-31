package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// deferScheduleInput 封装推迟待办时传给过渡期定时调度器的参数。
type deferScheduleInput struct {
	// Todo 是待推迟的原始 pending 待办条目。
	Todo TodoItem
	// After 是相对时长字符串（例如 30m、2h）。
	After string
	// At 是绝对 RFC3339 时间戳字符串。
	At string
	// Reason 是推迟原因，会在唤醒时作为提示信息返回。
	Reason string
}

// deferCancelFunc 在推迟标记失败时尽力撤回已安排的定时唤醒，避免同一事项产生重复待办。
//
// 返回值表示是否确认撤回成功；撤回工具缺失、调用失败或闹钟已触发时返回 false。
type deferCancelFunc func(ctx context.Context, todoID string) bool

// deferScheduleFunc 在 cron 并入引擎前，把待办安全调度到外部定时组件。
//
// 返回值：
//   - string：调度成功后写入待办 resolution 的确认摘要。
//   - error：调度失败时返回错误；调用方不得把待办标记为 deferred，避免丢失待办。
type deferScheduleFunc func(ctx context.Context, in deferScheduleInput) (string, error)

// todoService 封装 [TodoStore]，管理外部事件入队、待办查询与内置 todo__* 工具集。
type todoService struct {
	// store 是统一待办队列持久化端口。
	store TodoStore
	// fgTimeout 是内置待办工具的前台超时时长。
	fgTimeout time.Duration
	// deferFn 是推迟到定时唤醒的过渡调度回调。
	deferFn deferScheduleFunc
	// cancelDeferFn 可选；推迟标记失败时撤回已安排的定时唤醒。
	cancelDeferFn deferCancelFunc
	// logger 用于记录非致命日志。
	logger *slog.Logger
}

// newTodoService 构造 [todoService]。
func newTodoService(store TodoStore, logger *slog.Logger) *todoService {
	if logger == nil {
		logger = slog.Default()
	}
	return &todoService{store: store, fgTimeout: defaultActionTimeout, logger: logger}
}

// setDeferScheduler 绑定推迟待办使用的过渡期定时调度器。
func (s *todoService) setDeferScheduler(fn deferScheduleFunc, cancelFn deferCancelFunc) {
	s.deferFn = fn
	s.cancelDeferFn = cancelFn
}

// enqueueObservation 将外部观察幂等写入统一待办队列。
func (s *todoService) enqueueObservation(ctx context.Context, obs Observation) (TodoItem, bool, error) {
	if obs.Timestamp.IsZero() {
		obs.Timestamp = time.Now().UTC()
	}
	return s.store.EnqueueObservation(ctx, obs)
}

// listPending 全量返回当前处于 [TodoPending] 状态的待办，不设条数上限。
func (s *todoService) listPending(ctx context.Context) ([]TodoItem, error) {
	return s.store.ListTodos(ctx, TodoPending)
}

// ListTools 返回内置待办工具集的有序说明，均设为仅允许前台执行。
func (s *todoService) ListTools() []ToolSpec {
	fg := foregroundOnlyPolicy(s.fgTimeout)
	return []ToolSpec{
		{
			Name:        ToolTodoCreate,
			Description: "Create a pending item in the unified todo queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Optional todo ID (auto-generated if omitted)"},"title":{"type":"string","description":"Short todo title"},"detail":{"type":"string","description":"Additional details or context"}},"required":["title"]}`),
			Timeout:     fg,
		},
		{
			Name:        ToolTodoUpdate,
			Description: "Update the title or detail of an existing pending todo item.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to update"},"title":{"type":"string"},"detail":{"type":"string"}},"required":["id"]}`),
			Timeout:     fg,
		},
		{
			Name:        ToolTodoComplete,
			Description: "Mark a pending todo item as done and remove it from the active queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to complete"},"notes":{"type":"string","description":"Optional completion note"}},"required":["id"]}`),
			Timeout:     fg,
		},
		{
			Name:        ToolTodoAbandon,
			Description: "Abandon a pending todo item that will not be done and remove it from the active queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to abandon"},"reason":{"type":"string","description":"Why the todo is abandoned"}},"required":["id"]}`),
			Timeout:     fg,
		},
		{
			Name:        ToolTodoDefer,
			Description: "Defer a pending todo item to a future clock wakeup (provide after duration or at RFC3339). The item stays pending if scheduling fails.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to defer"},"after":{"type":"string","description":"Relative Go duration (e.g. 30m, 2h)"},"at":{"type":"string","description":"Absolute RFC3339 timestamp"},"reason":{"type":"string","description":"Reminder reason surfaced when woken up"}},"required":["id"]}`),
			Timeout:     fg,
		},
		{
			Name:        ToolTodoList,
			Description: "List todo items without removing them from the queue (default status: pending).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: pending (default), done, abandoned, deferred, or all"}}}`),
			Timeout:     fg,
		},
	}
}

// Call 执行内置待办工具调用；读取不会自动移出队列。
func (s *todoService) Call(ctx context.Context, call ToolCall) (ToolResult, error) {
	switch call.Name {
	case ToolTodoCreate:
		return s.callCreate(ctx, call), nil
	case ToolTodoUpdate:
		return s.callUpdate(ctx, call), nil
	case ToolTodoComplete:
		return s.callComplete(ctx, call), nil
	case ToolTodoAbandon:
		return s.callAbandon(ctx, call), nil
	case ToolTodoDefer:
		return s.callDefer(ctx, call), nil
	case ToolTodoList:
		return s.callList(ctx, call), nil
	default:
		return toolErrResult(call, "unknown todo tool "+call.Name), nil
	}
}

// callCreate 处理 todo__create 调用。
func (s *todoService) callCreate(ctx context.Context, call ToolCall) ToolResult {
	var args TodoCreateInput
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.CreateTodo(ctx, args)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return toolJSONResult(call, item)
}

// callUpdate 处理 todo__update 调用。
func (s *todoService) callUpdate(ctx context.Context, call ToolCall) ToolResult {
	var args TodoUpdateInput
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.UpdateTodo(ctx, args)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return toolJSONResult(call, item)
}

// callComplete 处理 todo__complete 调用。
func (s *todoService) callComplete(ctx context.Context, call ToolCall) ToolResult {
	var args struct {
		ID    string `json:"id"`
		Notes string `json:"notes"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.ResolveTodo(ctx, TodoResolveInput{
		ID:         args.ID,
		Status:     TodoDone,
		Resolution: strings.TrimSpace(args.Notes),
	})
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return toolJSONResult(call, item)
}

// callAbandon 处理 todo__abandon 调用。
func (s *todoService) callAbandon(ctx context.Context, call ToolCall) ToolResult {
	var args struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.ResolveTodo(ctx, TodoResolveInput{
		ID:         args.ID,
		Status:     TodoAbandoned,
		Resolution: strings.TrimSpace(args.Reason),
	})
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return toolJSONResult(call, item)
}

// callDefer 处理 todo__defer 调用，先成功调度定时唤醒，再把待办标记为 deferred。
//
// 调度失败时直接返回工具错误，待办保持 [TodoPending]，确保不会丢失。
func (s *todoService) callDefer(ctx context.Context, call ToolCall) ToolResult {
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
	item, err := s.store.GetTodo(ctx, args.ID)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if item.Status != TodoPending {
		return toolErrResult(call, fmt.Sprintf("todo %q is not pending (status=%s)", item.ID, item.Status))
	}
	if s.deferFn == nil {
		return toolErrResult(call, "defer scheduler unavailable; todo remains pending")
	}
	schedOut, err := s.deferFn(ctx, deferScheduleInput{
		Todo:   item,
		After:  strings.TrimSpace(args.After),
		At:     strings.TrimSpace(args.At),
		Reason: strings.TrimSpace(args.Reason),
	})
	if err != nil {
		return toolErrResult(call, fmt.Sprintf("defer schedule failed (todo remains pending): %v", err))
	}
	resolution := formatDeferResolution(args.Reason, schedOut)
	resolved, err := s.store.ResolveTodo(ctx, TodoResolveInput{
		ID:         item.ID,
		Status:     TodoDeferred,
		Resolution: resolution,
	})
	if err != nil {
		// 闹钟已安排但待办仍为 pending，撤回闹钟，避免到点后又生成一条重复待办。
		cancelled := false
		if s.cancelDeferFn != nil {
			cancelled = s.cancelDeferFn(ctx, item.ID)
		}
		if cancelled {
			return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending, scheduled wakeup cancelled): %v", err))
		}
		return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending; scheduled wakeup could not be confirmed cancelled and may still fire, do not schedule another wakeup for this todo): %v", err))
	}
	return toolJSONResult(call, resolved)
}

// callList 处理 todo__list 调用；传入 all 或空值按规则过滤。
func (s *todoService) callList(ctx context.Context, call ToolCall) ToolResult {
	var args struct {
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
		}
	}
	filter := strings.ToLower(strings.TrimSpace(args.Status))
	var status TodoStatus
	switch filter {
	case "", string(TodoPending):
		status = TodoPending
	case "all":
		status = ""
	default:
		status = TodoStatus(filter)
	}
	items, err := s.store.ListTodos(ctx, status)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if len(items) == 0 {
		return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
	}
	return toolJSONResult(call, items)
}

// formatDeferResolution 合并推迟原因与定时调度确认文本。
func formatDeferResolution(reason, schedOut string) string {
	r := strings.TrimSpace(reason)
	s := strings.TrimSpace(schedOut)
	switch {
	case r != "" && s != "":
		return r + " | " + s
	case r != "":
		return r
	default:
		return s
	}
}

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call ToolCall, v any) ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造业务错误工具结果。
func toolErrResult(call ToolCall, msg string) ToolResult {
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
