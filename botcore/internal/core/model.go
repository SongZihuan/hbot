package core

import (
	"context"
	"encoding/json"
	"time"
)

// Role 标识对话消息的发言角色。
type Role string

const (
	// RoleSystem 表示系统角色消息。
	RoleSystem Role = "system"
	// RoleUser 表示用户或事件观察消息。
	RoleUser Role = "user"
	// RoleAssistant 表示模型回复。
	RoleAssistant Role = "assistant"
	// RoleTool 表示工具执行结果。
	RoleTool Role = "tool"
)

// ToolSpec 描述暴露给语言模型的可调用工具。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// ToolCall 表示模型请求的一次工具调用。
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult 保存执行 ToolCall 后返回的输出。
type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	IsError    bool   `json:"is_error,omitempty"`
}

// Message 是 Bot 统一时间线中的一条记录。
type Message struct {
	ID         int64       `json:"id,omitempty"`
	Role       Role        `json:"role"`
	Content    string      `json:"content,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	CreatedAt  time.Time   `json:"created_at,omitempty"`
}

// Usage 记录模型提供方回报的 Token 消耗。
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// StopReason 说明模型生成为何停止。
type StopReason string

const (
	// StopReasonEndTurn 表示模型正常结束本步。
	StopReasonEndTurn StopReason = "end_turn"
	// StopReasonToolUse 表示模型请求调用工具。
	StopReasonToolUse StopReason = "tool_use"
	// StopReasonMaxTokens 表示生成因 Token 上限停止。
	StopReasonMaxTokens StopReason = "max_tokens"
	// StopReasonStopSequence 表示命中停止序列。
	StopReasonStopSequence StopReason = "stop_sequence"
	// StopReasonError 表示生成过程出错。
	StopReasonError StopReason = "error"
)

// ModelRequest 是发给 Model 的、与提供方无关的输入。
type ModelRequest struct {
	System    string     `json:"system,omitempty"`
	Messages  []Message  `json:"messages"`
	Tools     []ToolSpec `json:"tools,omitempty"`
	MaxTokens int        `json:"max_tokens,omitempty"`
}

// ModelResponse 是 Model 返回的、与提供方无关的输出。
type ModelResponse struct {
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	Usage      Usage      `json:"usage"`
	StopReason StopReason `json:"stop_reason"`
}

// Model 是 LLM 通信适配器实现的最小端口。
// 实现只负责线协议序列化与传输；Agent 循环编排放在 botcore/internal/core。
type Model interface {
	Generate(ctx context.Context, req ModelRequest) (*ModelResponse, error)
}
