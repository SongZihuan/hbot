package engine

import (
	"encoding/json"
	"time"
)

// 跨内核与内置工具集共享的协议常量，消除隐式魔术字符串。
const (
	// ToolMemoryRead 是读取一篇或多篇记忆文档的内置工具名。
	ToolMemoryRead = "memory__read"
	// ToolMemoryWrite 是创建或覆盖记忆文档的内置工具名。
	ToolMemoryWrite = "memory__write"
	// ToolMemoryEdit 是精确替换记忆文档片段的内置工具名。
	ToolMemoryEdit = "memory__edit"
	// ToolMemoryAppend 是向记忆文档末尾追加内容的内置工具名。
	ToolMemoryAppend = "memory__append"
	// ToolMemorySearch 是按关键词检索记忆文档的内置工具名。
	ToolMemorySearch = "memory__search"
	// ToolMemoryList 是列出所有记忆文档名的内置工具名。
	ToolMemoryList = "memory__list"
	// ToolMemoryDelete 是删除指定记忆文档的内置工具名。
	ToolMemoryDelete = "memory__delete"
	// ToolTodoCreate 是创建待办条目的内置工具名。
	ToolTodoCreate = "todo__create"
	// ToolTodoUpdate 是更新待办条目的内置工具名。
	ToolTodoUpdate = "todo__update"
	// ToolTodoComplete 是将待办标记为办完的内置工具名。
	ToolTodoComplete = "todo__complete"
	// ToolTodoAbandon 是将待办标记为放弃的内置工具名。
	ToolTodoAbandon = "todo__abandon"
	// ToolTodoDefer 是将待办推迟到定时唤醒的内置工具名。
	ToolTodoDefer = "todo__defer"
	// ToolTodoList 是查询待办列表的内置工具名。
	ToolTodoList = "todo__list"
	// ToolJobStatus 是查询后台任务状态的内置工具名。
	ToolJobStatus = "job__status"
	// ToolJobCancel 是取消运行中后台任务的内置工具名。
	ToolJobCancel = "job__cancel"
	// ToolCronNow 是返回当前时间的内置工具名。
	ToolCronNow = "cron__now"
	// ToolCronSchedule 是预约未来定时唤醒的内置工具名。
	ToolCronSchedule = "cron__schedule"
	// ToolCronCancel 是取消未触发定时唤醒的内置工具名。
	ToolCronCancel = "cron__cancel"
	// ToolCronList 是查询定时唤醒列表的内置工具名。
	ToolCronList = "cron__list"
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
	// Timeout 可选，声明该工具的前后台超时默认值与上限；为空时使用引擎默认外部工具策略。
	Timeout *ToolTimeoutPolicy `json:"timeout,omitempty"`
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
	// Reasoning 是模型推理或 thinking 全文；提供方未返回时为空。
	Reasoning string `json:"reasoning,omitempty"`
	// ToolCalls 是模型请求的动作列表。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Usage 是本次调用的 Token 消耗。
	Usage Usage `json:"usage"`
	// StopReason 说明本次生成停止原因。
	StopReason StopReason `json:"stop_reason"`
}

// Observation 是进入微内核的规范化外部观察事件。
type Observation struct {
	// ID 是持久化主键；未落盘时为 0。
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

// MemoryHit 描述一次关键词记忆检索命中项。
type MemoryHit struct {
	// Name 是命中的记忆文件名。
	Name string `json:"name"`
	// Score 是命中的关键词计数得分。
	Score int `json:"score"`
	// Content 是去除首尾空白后的记忆正文。
	Content string `json:"content"`
}

// MemoryEditInput 描述一次记忆片段精确替换输入。
type MemoryEditInput struct {
	// Name 是目标记忆文件名。
	Name string `json:"name"`
	// OldText 是待替换的原始精确文本。
	OldText string `json:"old_text"`
	// NewText 是替换后的新文本。
	NewText string `json:"new_text"`
}

// TodoStatus 表示统一待办队列条目的生命周期状态。
type TodoStatus string

const (
	// TodoPending 表示当前仍待处理，主循环会持续唤醒模型直到关闭。
	TodoPending TodoStatus = "pending"
	// TodoDone 表示该待办已办完。
	TodoDone TodoStatus = "done"
	// TodoAbandoned 表示该待办已放弃。
	TodoAbandoned TodoStatus = "abandoned"
	// TodoDeferred 表示该待办已推迟到定时唤醒。
	TodoDeferred TodoStatus = "deferred"
)

// TodoItem 描述统一持久化待办队列中的一条事项。
type TodoItem struct {
	// ID 是任务唯一标识（例如 T1 或迁移自旧收件箱的 I1）。
	ID string `json:"id"`
	// Title 是事项简短标题。
	Title string `json:"title"`
	// Detail 是补充说明或外部事件原始内容。
	Detail string `json:"detail,omitempty"`
	// Source 标识来源（如外部端点 ID 或 self）。
	Source string `json:"source,omitempty"`
	// EventName 是外部事件类型名；自建待办为空。
	EventName string `json:"event_name,omitempty"`
	// EventID 是上游事件唯一标识，配合 Source 做幂等去重。
	EventID string `json:"event_id,omitempty"`
	// Status 是当前状态，仅 pending 会留在活跃队列中驱动主循环。
	Status TodoStatus `json:"status"`
	// Resolution 记录办完备注、放弃原因或推迟调度结果。
	Resolution string `json:"resolution,omitempty"`
	// CreatedAt 是创建时间。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// TodoCreateInput 描述新建待办条目的入参。
type TodoCreateInput struct {
	// ID 可选；为空时由存储层自动生成递增 ID。
	ID string `json:"id,omitempty"`
	// Title 是事项简短标题；必填。
	Title string `json:"title"`
	// Detail 是事项补充详情。
	Detail string `json:"detail,omitempty"`
	// Source 标识来源；为空时默认 self。
	Source string `json:"source,omitempty"`
}

// TodoUpdateInput 描述更新既有待办条目的补丁入参；nil 字段保持不变。
type TodoUpdateInput struct {
	// ID 是目标待办 ID；必填。
	ID string `json:"id"`
	// Title 可选，更新事项标题。
	Title *string `json:"title,omitempty"`
	// Detail 可选，更新事项详情。
	Detail *string `json:"detail,omitempty"`
}

// TodoResolveInput 描述将一条 pending 待办移出队列的结局入参。
type TodoResolveInput struct {
	// ID 是目标待办 ID；必填。
	ID string `json:"id"`
	// Status 是目标结局状态，仅允许 [TodoDone]、[TodoAbandoned] 或 [TodoDeferred]。
	Status TodoStatus `json:"status"`
	// Resolution 记录办完备注、放弃原因或推迟调度结果。
	Resolution string `json:"resolution,omitempty"`
}
