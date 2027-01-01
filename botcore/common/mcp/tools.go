package mcp

import "encoding/json"

// ToolSpec 描述 MCP 端点暴露的单个工具定义。
type ToolSpec struct {
	// Name 是限定工具名。
	Name string `json:"name"`
	// Description 是工具用途说明。
	Description string `json:"description,omitempty"`
	// InputSchema 是入参 JSON Schema。
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// ToolCall 描述一次对 MCP 端点的工具调用请求。
type ToolCall struct {
	// ID 是调用唯一标识，用于配对工具结果。
	ID string `json:"id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Arguments 是工具入参 JSON。
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult 保存 MCP 端点执行 [ToolCall] 后的输出。
type ToolResult struct {
	// ToolCallID 对应前置 [ToolCall.ID]。
	ToolCallID string `json:"tool_call_id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Content 是返回给上层的文本结果。
	Content string `json:"content"`
	// IsError 标记该结果是否为业务错误。
	IsError bool `json:"is_error,omitempty"`
}
