package store

import (
	"encoding/json"
	"time"
)

// TimelineToolCall 保存时间线消息中的单条工具调用持久化记录。
type TimelineToolCall struct {
	// ID 是调用唯一标识，用于配对工具结果。
	ID string `json:"id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Arguments 是工具入参 JSON。
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// TimelineToolResult 保存时间线消息中的单条工具执行结果持久化记录。
type TimelineToolResult struct {
	// ToolCallID 对应前置 [TimelineToolCall.ID]。
	ToolCallID string `json:"tool_call_id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Content 是返回给模型观察的文本结果。
	Content string `json:"content"`
	// IsError 标记该结果是否为业务错误。
	IsError bool `json:"is_error,omitempty"`
}

// TimelineMessage 是单一连续时间线中的持久化消息记录。
type TimelineMessage struct {
	// ID 是持久化自增 ID；尚未落盘时为 0。
	ID int64 `json:"id,omitempty"`
	// Role 标识消息角色字符串（如 system、user、assistant、tool）。
	Role string `json:"role"`
	// Content 是纯文本内容。
	Content string `json:"content,omitempty"`
	// ToolCalls 是助手发起的工具调用列表。
	ToolCalls []TimelineToolCall `json:"tool_calls,omitempty"`
	// ToolResult 是工具角色对应的执行结果。
	ToolResult *TimelineToolResult `json:"tool_result,omitempty"`
	// CreatedAt 是消息创建时间。
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// TimelineSummary 保存较早时间线条目压缩后的滚动摘要。
type TimelineSummary struct {
	// Summary 是摘要文本。
	Summary string `json:"summary"`
	// CompactedUpTo 是已压缩到的最大时间线 ID。
	CompactedUpTo int64 `json:"compacted_up_to"`
	// StepCount 是累计已压缩次数。
	StepCount int `json:"step_count"`
	// UpdatedAt 是摘要更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}
