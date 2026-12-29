package engine

import "encoding/json"

// 跨内核与编排层共享的协议常量，消除隐式魔术字符串。
const (
	// EventNameKick 是启动后存在未读事件时的内部自举事件名。
	EventNameKick = "kick"
	// EventNameActionTimeout 是动作协程超时后的内部事件名。
	EventNameActionTimeout = "action_timeout"
	// SleepGateMarker 是休眠门禁提示文本标记，用于统计连续驳回次数。
	SleepGateMarker = "[sleep gate]"
	// ToolInboxMarkRead 是确认收件箱事件已读的内置工具名。
	ToolInboxMarkRead = "inbox__mark_read"
	// ToolInboxList 是查询收件箱事件的内置工具名。
	ToolInboxList = "inbox__list"
)

// ThinkTaskView 描述一个正在运行的思考任务视图。
type ThinkTaskView struct {
	// ID 是单调递增的思考任务 ID。
	ID uint64
	// Model 是该思考任务使用的已注册模型名。
	Model string
}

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
	// Model 是产生思考结果的模型注册名。
	Model string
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
	// Text 是内部事件附带文本。
	Text string
	// Err 是失败事件的错误文本。
	Err string
}

// StateView 是传给 [Program.Decide] 的只读调度状态快照。
type StateView struct {
	// Now 是 RFC3339 格式的当前时间。
	Now string
	// BotID 是当前 Bot 标识。
	BotID string
	// Thinking 表示是否至少有一个活跃思考任务。
	Thinking bool
	// ActiveThinks 是当前全部正在运行的思考任务列表。
	ActiveThinks []ThinkTaskView
	// ActiveActions 是活跃动作数量。
	ActiveActions int
	// UnreadIDs 是尚未确认的收件箱事件 ID 列表。
	UnreadIDs []int64
	// PendingCount 是尚未随思考落盘的待观察事件数量。
	PendingCount int
	// GateRejects 是连续休眠门禁驳回次数。
	GateRejects int
}

// DirectiveKind 标识 [Program] 返回的编排指令类型。
type DirectiveKind string

const (
	// DirectiveThink 请求派生一次思考协程。
	DirectiveThink DirectiveKind = "think"
	// DirectiveCancelThink 请求取消思考协程（ThinkID 为 0 时取消全部）。
	DirectiveCancelThink DirectiveKind = "cancel_think"
	// DirectiveAct 请求派生一个动作协程执行工具。
	DirectiveAct DirectiveKind = "act"
	// DirectiveCancelAction 请求取消指定 CallID 的动作协程。
	DirectiveCancelAction DirectiveKind = "cancel_action"
	// DirectiveAck 请求直接标记指定收件箱事件为已读。
	DirectiveAck DirectiveKind = "ack"
	// DirectiveNote 请求向时间线注入一条内部提示。
	DirectiveNote DirectiveKind = "note"
	// DirectiveEmit 请求向主循环投递一条内部事件。
	DirectiveEmit DirectiveKind = "emit"
	// DirectiveCompact 请求检查并执行时间线滚动压缩。
	DirectiveCompact DirectiveKind = "compact"
)

// Directive 是 [Program.Decide] 返回的一条编排指令。
type Directive struct {
	// Kind 指定指令类型。
	Kind DirectiveKind
	// Model 供 think 使用，指定模型注册名；为空时使用默认模型。
	Model string
	// ThinkID 供 cancel_think 使用；为 0 表示取消全部活跃思考任务。
	ThinkID uint64
	// Toolset 供 act 使用，显式指定工具集名；为空时按工具名自动路由。
	Toolset string
	// CallID 供 act 与 cancel_action 使用。
	CallID string
	// Tool 供 act 使用，指定工具名。
	Tool string
	// Args 供 act 使用，指定工具入参 JSON。
	Args json.RawMessage
	// InboxIDs 供 ack 使用。
	InboxIDs []int64
	// Text 供 note 与 emit 使用。
	Text string
	// EventName 供 emit 使用。
	EventName string
}
