package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// todoService 封装 [storecontract.TodoStore]，管理外部事件入队、待办查询与内置 todo__* 工具集。
type todoService struct {
	// store 是统一待办队列持久化端口。
	store storecontract.TodoStore
	// fgTimeout 是内置待办工具的前台超时时长。
	fgTimeout time.Duration
	// cron 是引擎内置定时调度器，用于推迟待办与在办完/放弃时清理关联定时。
	cron *cronManager
	// logger 用于记录非致命日志。
	logger *slog.Logger
	// events 是可选的结构化运行事件槽。
	events llmcontract.EventSink
	// engine 用于把新 pending 待办记为 todo_in。
	engine *Engine
}

// newTodoService 构造 [todoService]。
func newTodoService(store storecontract.TodoStore, logger *slog.Logger) *todoService {
	if logger == nil {
		logger = slog.Default()
	}
	return &todoService{store: store, fgTimeout: defaultActionTimeout, logger: logger}
}

// setCron 绑定引擎内置定时调度器。
func (s *todoService) setCron(c *cronManager) {
	s.cron = c
}

// enqueueObservation 将外部观察幂等写入统一待办队列。
func (s *todoService) enqueueObservation(ctx context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	if obs.Timestamp.IsZero() {
		obs.Timestamp = time.Now().UTC()
	}
	item, newly, err := s.store.EnqueueObservation(ctx, obs)
	if err == nil && newly && s.engine != nil {
		s.engine.notePendingTodos([]storecontract.TodoItem{item})
	}
	return item, newly, err
}

// listPending 全量返回当前处于 [storecontract.TodoPending] 状态的待办，不设条数上限。
func (s *todoService) listPending(ctx context.Context) ([]storecontract.TodoItem, error) {
	return s.store.ListTodos(ctx, storecontract.TodoPending)
}

// ListTools 返回内置待办工具集的有序说明，均设为仅允许前台执行。
func (s *todoService) ListTools() []llmcontract.ToolSpec {
	fg := foregroundOnlyPolicy(s.fgTimeout)
	return []llmcontract.ToolSpec{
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
			Description: "Defer a pending todo item to a future cron wakeup (provide after duration or at RFC3339). The item stays pending if scheduling fails.",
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
func (s *todoService) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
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
func (s *todoService) callCreate(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args storecontract.TodoCreateInput
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.CreateTodo(ctx, args)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if s.engine != nil {
		s.engine.notePendingTodos([]storecontract.TodoItem{item})
	}
	return toolJSONResult(call, item)
}

// callUpdate 处理 todo__update 调用。
func (s *todoService) callUpdate(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args storecontract.TodoUpdateInput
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
func (s *todoService) callComplete(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID    string `json:"id"`
		Notes string `json:"notes"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.ResolveTodo(ctx, storecontract.TodoResolveInput{
		ID:         args.ID,
		Status:     storecontract.TodoDone,
		Resolution: strings.TrimSpace(args.Notes),
	})
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if s.engine != nil {
		s.engine.emitTodo(eventTodoOut, item)
	}
	s.cancelLinkedCrons(ctx, item.ID)
	return toolJSONResult(call, item)
}

// callAbandon 处理 todo__abandon 调用。
func (s *todoService) callAbandon(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	item, err := s.store.ResolveTodo(ctx, storecontract.TodoResolveInput{
		ID:         args.ID,
		Status:     storecontract.TodoAbandoned,
		Resolution: strings.TrimSpace(args.Reason),
	})
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if s.engine != nil {
		s.engine.emitTodo(eventTodoOut, item)
	}
	s.cancelLinkedCrons(ctx, item.ID)
	return toolJSONResult(call, item)
}

// cancelLinkedCrons 在待办办完或放弃后尽力清理绑定到该待办的未触发定时，不影响独立调度的定时。
func (s *todoService) cancelLinkedCrons(ctx context.Context, todoID string) {
	if s.cron == nil {
		return
	}
	// 待办状态已经提交，清理不受本次工具调用的超时或突发中断影响。
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.fgTimeout)
	defer cancel()
	if _, err := s.cron.cancelByTodo(cleanCtx, todoID); err != nil {
		s.logger.Warn("engine: cancel linked crons failed", "todo_id", todoID, "err", err)
	}
}

// callDefer 处理 todo__defer 调用，先成功调度定时唤醒，再把待办标记为 deferred。
//
// 调度失败时直接返回工具错误，待办保持 [storecontract.TodoPending]，确保不会丢失。
func (s *todoService) callDefer(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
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
	if item.Status != storecontract.TodoPending {
		return toolErrResult(call, fmt.Sprintf("todo %q is not pending (status=%s)", item.ID, item.Status))
	}
	if s.cron == nil {
		return toolErrResult(call, "defer scheduler unavailable; todo remains pending")
	}
	entry, err := s.cron.deferTodo(ctx, deferTodoInput{
		Todo:   item,
		After:  strings.TrimSpace(args.After),
		At:     strings.TrimSpace(args.At),
		Reason: strings.TrimSpace(args.Reason),
	})
	if err != nil {
		return toolErrResult(call, fmt.Sprintf("defer schedule failed (todo remains pending): %v", err))
	}
	schedRaw, _ := json.Marshal(entry)
	resolution := formatDeferResolution(args.Reason, string(schedRaw))
	resolved, err := s.store.ResolveTodo(ctx, storecontract.TodoResolveInput{
		ID:         item.ID,
		Status:     storecontract.TodoDeferred,
		Resolution: resolution,
	})
	if err != nil {
		// 定时已安排但待办仍为 pending，撤回定时，避免到点后又生成一条重复待办。
		cancelled := s.cron.cancelDeferredTodo(ctx, item.ID)
		if cancelled {
			return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending, scheduled wakeup cancelled): %v", err))
		}
		return toolErrResult(call, fmt.Sprintf("defer mark failed (todo remains pending; scheduled wakeup could not be confirmed cancelled and may still fire, do not schedule another wakeup for this todo): %v", err))
	}
	if s.engine != nil {
		s.engine.emitTodo(eventTodoOut, resolved)
	}
	return toolJSONResult(call, resolved)
}

// callList 处理 todo__list 调用；传入 all 或空值按规则过滤。
func (s *todoService) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
		}
	}
	filter := strings.ToLower(strings.TrimSpace(args.Status))
	var status storecontract.TodoStatus
	switch filter {
	case "", string(storecontract.TodoPending):
		status = storecontract.TodoPending
	case "all":
		status = ""
	default:
		status = storecontract.TodoStatus(filter)
	}
	items, err := s.store.ListTodos(ctx, status)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if len(items) == 0 {
		return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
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
