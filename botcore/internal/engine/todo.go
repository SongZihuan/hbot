package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
)

const (
	// maxSnapshotTodos 限制单次思考前注入的活跃待办条数。
	maxSnapshotTodos = 20
	// maxTodoNoteSnapshotBytes 限制单条待办备注在快照中的最大字节数。
	maxTodoNoteSnapshotBytes = 200
)

// todoService 封装 [TodoStore]，提供思考前活跃任务快照与内置 todo__* 工具集。
type todoService struct {
	// store 是待办任务持久化端口。
	store TodoStore
	// logger 用于记录读取快照时的非致命警告。
	logger *slog.Logger
}

// newTodoService 构造 [todoService]。
func newTodoService(store TodoStore, logger *slog.Logger) *todoService {
	if logger == nil {
		logger = slog.Default()
	}
	return &todoService{store: store, logger: logger}
}

// ActiveSnapshot 返回最多 [maxSnapshotTodos] 条活跃待办的摘要快照。
//
// 当无活跃任务或读取失败时返回空字符串，不会阻断思考。
func (s *todoService) ActiveSnapshot(ctx context.Context) string {
	if s == nil || s.store == nil {
		return ""
	}
	items, err := s.store.ListTodos(ctx, "active")
	if err != nil {
		s.logger.Warn("engine: list active todos for snapshot failed", "err", err)
		return ""
	}
	if len(items) == 0 {
		return ""
	}
	if len(items) > maxSnapshotTodos {
		items = items[:maxSnapshotTodos]
	}

	var b strings.Builder
	b.WriteString("[Active Todos]\n")
	for _, item := range items {
		fmt.Fprintf(&b, "- [%s] (%s) %s", item.ID, item.Status, item.Title)
		if item.WaitingFor != "" {
			fmt.Fprintf(&b, " | waiting_for=%s", item.WaitingFor)
		}
		if item.NotifyTarget != "" {
			fmt.Fprintf(&b, " | notify=%s", item.NotifyTarget)
		}
		if notes := strings.TrimSpace(item.Notes); notes != "" {
			fmt.Fprintf(&b, " | notes=%s", TruncateUTF8(notes, maxTodoNoteSnapshotBytes))
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// ListTools 返回内置待办工具集的有序说明。
func (s *todoService) ListTools() []ToolSpec {
	return []ToolSpec{
		{
			Name:        ToolTodoCreate,
			Description: "Create a task card in the persistent todo list.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Optional task ID (auto-generated if omitted)"},"title":{"type":"string","description":"Short task title"},"status":{"type":"string","description":"Initial status: doing (default), waiting, or blocked"},"waiting_for":{"type":"string","description":"External callback or condition being waited on"},"notify_target":{"type":"string","description":"Target channel/recipient to notify when resolved"},"notes":{"type":"string","description":"Additional task details"}},"required":["title"]}`),
		},
		{
			Name:        ToolTodoUpdate,
			Description: "Update an existing todo task.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Task ID to update"},"title":{"type":"string"},"status":{"type":"string","description":"New status: doing, waiting, blocked, or done"},"waiting_for":{"type":"string"},"notify_target":{"type":"string"},"notes":{"type":"string"}},"required":["id"]}`),
		},
		{
			Name:        ToolTodoComplete,
			Description: "Mark a todo task as done.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Task ID to mark done"},"notes":{"type":"string","description":"Optional completion note"}},"required":["id"]}`),
		},
		{
			Name:        ToolTodoList,
			Description: "List todo tasks (default filter: active).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: active (default), all, doing, waiting, blocked, or done"}}}`),
		},
	}
}

// Call 执行内置待办工具调用。
func (s *todoService) Call(ctx context.Context, call ToolCall) (ToolResult, error) {
	switch call.Name {
	case ToolTodoCreate:
		return s.callCreate(ctx, call), nil
	case ToolTodoUpdate:
		return s.callUpdate(ctx, call), nil
	case ToolTodoComplete:
		return s.callComplete(ctx, call), nil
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
	raw, _ := json.Marshal(item)
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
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
	raw, _ := json.Marshal(item)
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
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
	item, err := s.store.CompleteTodo(ctx, args.ID, args.Notes)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	raw, _ := json.Marshal(item)
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// callList 处理 todo__list 调用。
func (s *todoService) callList(ctx context.Context, call ToolCall) ToolResult {
	var args struct {
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
		}
	}
	items, err := s.store.ListTodos(ctx, args.Status)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if len(items) == 0 {
		return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
	}
	raw, _ := json.Marshal(items)
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}
