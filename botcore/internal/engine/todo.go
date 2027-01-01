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

// todoService 封装 [storecontract.TodoStore]，管理外部事件入队、待办查询与单领域 todo__* 工具集。
type todoService struct {
	// store 是统一待办队列持久化端口。
	store storecontract.TodoStore
	// fgTimeout 是内置待办工具的前台超时时长。
	fgTimeout time.Duration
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
			Name:        ToolTodoList,
			Description: "List todo items without removing them from the queue (default status: pending).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: pending (default), done, abandoned, deferred, or all"}}}`),
			Timeout:     fg,
		},
	}
}

// Call 执行内置单领域待办工具调用；读取不会自动移出队列。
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
	return toolJSONResult(call, item)
}

// prepareDefer 校验待推迟的待办存在且处于 pending 状态，返回其完整记录供协调层安排定时唤醒。
func (s *todoService) prepareDefer(ctx context.Context, id string) (storecontract.TodoItem, error) {
	if strings.TrimSpace(id) == "" {
		return storecontract.TodoItem{}, fmt.Errorf("id is required")
	}
	item, err := s.store.GetTodo(ctx, id)
	if err != nil {
		return storecontract.TodoItem{}, err
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending (status=%s)", item.ID, item.Status)
	}
	return item, nil
}

// markDeferred 将已安排定时唤醒的待办标记为 deferred，返回更新后的记录。
func (s *todoService) markDeferred(ctx context.Context, id, reason, schedOut string) (storecontract.TodoItem, error) {
	resolution := formatDeferResolution(reason, schedOut)
	return s.store.ResolveTodo(ctx, storecontract.TodoResolveInput{
		ID:         id,
		Status:     storecontract.TodoDeferred,
		Resolution: resolution,
	})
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
