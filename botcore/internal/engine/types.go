package engine

import (
	"encoding/json"
	"time"
)

// Role 标识对话消息的发言角色。
type Role string

const (
	// RoleSystem 表示系统提示消息。
	RoleSystem Role = "system"
	// RoleUser 表示用户或外部观察消息。
	RoleUser Role = "user"
	// RoleAssistant 表示模型回复。
	RoleAssistant Role = "assistant"
	// RoleTool 表示工具执行结果。
	RoleTool Role = "tool"
)

// ToolSpec 描述暴露给语言模型的工具说明。
type ToolSpec struct {
	// Name 是限定工具名。
	Name string `json:"name"`
	// Description 是给模型看的用途说明。
	Description string `json:"description,omitempty"`
	// InputSchema 是入参 JSON Schema。
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// ToolCall 描述一次待执行或已发起的工具调用。
type ToolCall struct {
	// ID 是调用唯一标识，用于配对工具结果。
	ID string `json:"id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Arguments 是工具入参 JSON。
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult 保存执行 [ToolCall] 后的输出。
type ToolResult struct {
	// ToolCallID 对应前置 [ToolCall.ID]。
	ToolCallID string `json:"tool_call_id"`
	// Name 是目标工具名。
	Name string `json:"name"`
	// Content 是返回给模型观察的文本结果。
	Content string `json:"content"`
	// IsError 标记该结果是否为业务错误。
	IsError bool `json:"is_error,omitempty"`
}

// Message 是单一连续时间线及模型请求中的单条消息记录。
type Message struct {
	// ID 是持久化自增 ID；尚未落盘或仅用于拼装时为 0。
	ID int64 `json:"id,omitempty"`
	// Role 标识消息角色。
	Role Role `json:"role"`
	// Content 是纯文本内容。
	Content string `json:"content,omitempty"`
	// ToolCalls 是助手发起的工具调用列表。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolResult 是工具角色对应的执行结果。
	ToolResult *ToolResult `json:"tool_result,omitempty"`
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

// Usage 记录模型提供方回报的 Token 消耗。
type Usage struct {
	// InputTokens 是输入 Token 数。
	InputTokens int `json:"input_tokens"`
	// OutputTokens 是输出 Token 数。
	OutputTokens int `json:"output_tokens"`
	// TotalTokens 是输入与输出总计 Token 数。
	TotalTokens int `json:"total_tokens"`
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

// ThinkRequest 是发给 [Model] 的单次思考输入快照。
type ThinkRequest struct {
	// System 是系统提示词。
	System string `json:"system,omitempty"`
	// Messages 是有序对话消息。
	Messages []Message `json:"messages"`
	// Tools 是本次允许模型调用的工具列表。
	Tools []ToolSpec `json:"tools,omitempty"`
	// MaxTokens 可选，覆盖本次生成的最大 Token 数。
	MaxTokens int `json:"max_tokens,omitempty"`
}

// ThinkResponse 是 [Model] 返回的单次思考产出。
type ThinkResponse struct {
	// Content 是模型文本输出。
	Content string `json:"content,omitempty"`
	// ToolCalls 是模型请求的动作列表。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Usage 是本次调用的 Token 消耗。
	Usage Usage `json:"usage"`
	// StopReason 说明本次生成停止原因。
	StopReason StopReason `json:"stop_reason"`
}

// Observation 是进入微内核的规范化外部观察事件。
type Observation struct {
	// ID 是收件箱落盘后的主键；未落盘时为 0。
	ID int64 `json:"id,omitempty"`
	// EndpointID 是产生该事件的端点 ID。
	EndpointID string `json:"endpoint_id"`
	// EventID 是上游事件唯一标识，用于幂等去重。
	EventID string `json:"event_id,omitempty"`
	// EventName 是事件类型名。
	EventName string `json:"event_name"`
	// Cursor 是上游事件游标。
	Cursor string `json:"cursor,omitempty"`
	// Text 是可读事件文本。
	Text string `json:"text"`
	// RawData 是原始 JSON 载荷。
	RawData json.RawMessage `json:"raw_data,omitempty"`
	// Timestamp 是事件产生时间。
	Timestamp time.Time `json:"timestamp"`
}

// InboxStatus 表示持久化收件箱事件的生命周期状态。
type InboxStatus string

const (
	// InboxUnread 表示事件已落盘但尚未确认。
	InboxUnread InboxStatus = "unread"
	// InboxRead 表示事件已显式确认。
	InboxRead InboxStatus = "read"
	// InboxDead 表示事件失败次数达到上限，不再自动重试。
	InboxDead InboxStatus = "dead"
)

// InboxRecord 对应持久化 inbox 表中的一条入站事件记录。
type InboxRecord struct {
	// ID 是持久化自增主键。
	ID int64 `json:"id"`
	// EndpointID 是事件来源端点 ID。
	EndpointID string `json:"endpoint_id"`
	// EventID 是上游事件唯一标识，用于幂等去重。
	EventID string `json:"event_id,omitempty"`
	// EventName 是事件类型名。
	EventName string `json:"event_name"`
	// Cursor 是上游事件游标。
	Cursor string `json:"cursor,omitempty"`
	// Text 是可读事件摘要。
	Text string `json:"text"`
	// RawData 是原始 JSON 载荷。
	RawData json.RawMessage `json:"raw_data,omitempty"`
	// Status 是事件状态。
	Status InboxStatus `json:"status"`
	// Policy 是可选策略标签。
	Policy string `json:"policy,omitempty"`
	// Attempts 是累计失败次数。
	Attempts int `json:"attempts"`
	// LastError 是最近一次失败信息。
	LastError string `json:"last_error,omitempty"`
	// Timestamp 是事件产生时间。
	Timestamp time.Time `json:"timestamp"`
	// ReceivedAt 是落盘时间。
	ReceivedAt time.Time `json:"received_at"`
}

// CursorRecord 对应上游事件消费游标记录。
type CursorRecord struct {
	// EndpointID 是端点 ID。
	EndpointID string `json:"endpoint_id"`
	// EventName 是事件类型名。
	EventName string `json:"event_name"`
	// Cursor 是最新消费游标。
	Cursor string `json:"cursor"`
	// UpdatedAt 是游标更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// ProgramRecord 对应持久化 Starlark 编排程序记录。
type ProgramRecord struct {
	// Name 是程序名（默认主程序为 "main"）。
	Name string `json:"name"`
	// Source 是 Starlark 源码。
	Source string `json:"source"`
	// Version 每次更新自增。
	Version int `json:"version"`
	// UpdatedAt 是最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}
