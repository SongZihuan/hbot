package todo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// ToolCreate 是创建待办条目的内置工具名。
	ToolCreate = "todo__create"
	// ToolUpdate 是更新待办条目的内置工具名。
	ToolUpdate = "todo__update"
	// ToolComplete 是将待办标记为办完的内置工具名。
	ToolComplete = "todo__complete"
	// ToolAbandon 是将待办标记为放弃的内置工具名。
	ToolAbandon = "todo__abandon"
	// ToolDefer 是将待办推迟到定时唤醒的内置工具名；由上层协调层注册并处理。
	ToolDefer = "todo__defer"
	// ToolList 是查询待办列表的内置工具名。
	ToolList = "todo__list"
)

// ListTools 返回内置待办工具集的有序说明；超时策略由上层统一补齐为仅允许前台执行。
func (s *Service) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolCreate,
			Description: "Create a pending item in the unified todo queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Optional todo ID (auto-generated if omitted)"},"title":{"type":"string","description":"Short todo title"},"detail":{"type":"string","description":"Additional details or context"}},"required":["title"]}`),
		},
		{
			Name:        ToolUpdate,
			Description: "Update the title or detail of an existing pending todo item.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to update"},"title":{"type":"string"},"detail":{"type":"string"}},"required":["id"]}`),
		},
		{
			Name:        ToolComplete,
			Description: "Mark a pending todo item as done and remove it from the active queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to complete"},"notes":{"type":"string","description":"Optional completion note"}},"required":["id"]}`),
		},
		{
			Name:        ToolAbandon,
			Description: "Abandon a pending todo item that will not be done and remove it from the active queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Todo ID to abandon"},"reason":{"type":"string","description":"Why the todo is abandoned"}},"required":["id"]}`),
		},
		{
			Name:        ToolList,
			Description: "List todo items without removing them from the queue (default status: pending).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: pending (default), done, abandoned, deferred, or all"}}}`),
		},
	}
}

// Call 执行内置单领域待办工具调用；读取不会自动移出队列。
func (s *Service) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolCreate:
		return s.callCreate(ctx, call), nil
	case ToolUpdate:
		return s.callUpdate(ctx, call), nil
	case ToolComplete:
		return s.callComplete(ctx, call), nil
	case ToolAbandon:
		return s.callAbandon(ctx, call), nil
	case ToolList:
		return s.callList(ctx, call), nil
	default:
		return toolErrResult(call, "unknown todo tool "+call.Name), nil
	}
}

// callCreate 处理 todo__create 调用。
func (s *Service) callCreate(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args storecontract.TodoCreateInput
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
func (s *Service) callUpdate(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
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
func (s *Service) callComplete(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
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
	return toolJSONResult(call, item)
}

// callAbandon 处理 todo__abandon 调用。
func (s *Service) callAbandon(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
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
	return toolJSONResult(call, item)
}

// callList 处理 todo__list 调用；传入 all 或空值按规则过滤。
func (s *Service) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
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

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造待办工具业务错误结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
