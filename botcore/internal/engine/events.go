package engine

// 跨内核与内置工具集共享的协议常量，消除隐式魔术字符串。
const (
	// EventNameKick 是启动后存在未读事件时的内部自举事件名。
	EventNameKick = "kick"
	// EventNameActionTimeout 是动作协程超时后的内部事件名。
	EventNameActionTimeout = "action_timeout"
	// SleepGateMarker 是休眠门禁提示文本标记。
	SleepGateMarker = "[sleep gate]"
	// ToolInboxMarkRead 是确认收件箱事件已读的内置工具名。
	ToolInboxMarkRead = "inbox__mark_read"
	// ToolInboxList 是查询收件箱事件的内置工具名。
	ToolInboxList = "inbox__list"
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
	// ToolTodoCreate 是创建待办任务卡片的内置工具名。
	ToolTodoCreate = "todo__create"
	// ToolTodoUpdate 是更新待办任务卡片的内置工具名。
	ToolTodoUpdate = "todo__update"
	// ToolTodoComplete 是将待办任务标记为完成的内置工具名。
	ToolTodoComplete = "todo__complete"
	// ToolTodoList 是查询待办任务列表的内置工具名。
	ToolTodoList = "todo__list"
)

// EventKind 标识进入 [Engine] 主循环的统一事件类型。
type EventKind string

const (
	// EventExternal 表示事件源送达的外部观察事件。
	EventExternal EventKind = "external"
	// EventThinkDone 表示思考协程成功完成。
	EventThinkDone EventKind = "think_done"
	// EventThinkFailed 表示思考协程失败。
	EventThinkFailed EventKind = "think_failed"
	// EventActionDone 表示动作协程完成。
	EventActionDone EventKind = "action_done"
	// EventActionFailed 表示动作协程失败或超时。
	EventActionFailed EventKind = "action_failed"
	// EventInternal 表示循环自身产生的定时或启动事件。
	EventInternal EventKind = "internal"
)

// Event 是流入单协程主循环的统一事件。
type Event struct {
	// Kind 标识事件类型。
	Kind EventKind
	// Obs 是 [EventExternal] 携带的外部观察。
	Obs Observation
	// InboxID 是外部事件落盘后的收件箱 ID。
	InboxID int64
	// ThinkID 用于过滤已被取消的过期思考事件。
	ThinkID uint64
	// Thought 是 [EventThinkDone] 的文本输出。
	Thought string
	// ToolCalls 是 [EventThinkDone] 的工具调用列表。
	ToolCalls []ToolCall
	// CallID 对应动作协程或超时事件。
	CallID string
	// ToolName 是动作对应的工具名。
	ToolName string
	// Result 是动作执行结果。
	Result ToolResult
	// Name 是内部事件名（如 [EventNameKick]、[EventNameActionTimeout]）。
	Name string
	// Err 是失败事件的错误文本。
	Err string
}
