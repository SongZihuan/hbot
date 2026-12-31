package engine

import "context"

// EventSink 是 O/T/A 无状态协程回传统一 [Event] 的只写投递口。
//
// 返回值：
//   - true：事件已成功投入本次运行的事件队列。
//   - false：ctx 已取消，协程应尽快退出。
type EventSink func(ctx context.Context, ev Event) bool

// EventSource 是供观察（O）协程持续采集外部信号的被动事件源，不持有 *[Engine]。
type EventSource interface {
	Run(ctx context.Context, emit EventSink) error
}

// EventSourceFunc 把普通函数适配为 [EventSource]。
type EventSourceFunc func(ctx context.Context, emit EventSink) error

// Run 调用 f 完成事件采集。
func (f EventSourceFunc) Run(ctx context.Context, emit EventSink) error {
	return f(ctx, emit)
}

// Model 是供思考（T）协程调用的无状态推理模型端口。
type Model interface {
	Generate(ctx context.Context, req ThinkRequest) (*ThinkResponse, error)
}

// Toolset 是供行动（A）协程调用的工具集合端口。
type Toolset interface {
	ListTools() []ToolSpec
	Call(ctx context.Context, call ToolCall) (ToolResult, error)
}

// TimelineStore 定义时间线与滚动摘要持久化端口。
type TimelineStore interface {
	AppendTimeline(ctx context.Context, msg Message) (int64, error)
	ListActiveTimeline(ctx context.Context, limit int) ([]Message, error)
	CompactTimeline(ctx context.Context, upToID int64, sum TimelineSummary) error
	LoadSummary(ctx context.Context) (*TimelineSummary, error)
}

// InboxStore 定义收件箱持久化端口。
type InboxStore interface {
	EnqueueInbox(ctx context.Context, ev InboxRecord) (id int64, newly bool, err error)
	ListInbox(ctx context.Context, status InboxStatus, limit int) ([]InboxRecord, error)
	MarkInboxRead(ctx context.Context, ids []int64) error
	RecordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error
}

// MemoryStore 定义长期记忆文档持久化端口。
type MemoryStore interface {
	ReadMemory(ctx context.Context, name string, names []string) (string, error)
	WriteMemory(ctx context.Context, name, content string) (string, error)
	EditMemory(ctx context.Context, in MemoryEditInput) (string, error)
	AppendMemory(ctx context.Context, name, content string) (string, error)
	SearchMemory(ctx context.Context, query string, limit int) ([]MemoryHit, error)
	ListMemory(ctx context.Context) ([]string, error)
	DeleteMemory(ctx context.Context, name string) (string, error)
}

// TodoStore 定义待办任务卡片持久化端口。
type TodoStore interface {
	CreateTodo(ctx context.Context, in TodoCreateInput) (TodoItem, error)
	UpdateTodo(ctx context.Context, in TodoUpdateInput) (TodoItem, error)
	CompleteTodo(ctx context.Context, id, notes string) (TodoItem, error)
	ListTodos(ctx context.Context, status string) ([]TodoItem, error)
}

// Store 是 [Engine] 消费的组合存储端口，同时包含时间线与收件箱能力。
type Store interface {
	TimelineStore
	InboxStore
}

// CursorReader 读取某端点事件流上次保存的 SEP-3415 游标，供 MCP 适配层消费。
type CursorReader interface {
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
}
