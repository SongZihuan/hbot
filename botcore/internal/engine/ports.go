package engine

import (
	"context"
	"time"
)

// ObservationSink 是后台事件源协程把外部观察写入持久化待办队列的投递口。
//
// 返回值：
//   - true：调用方可继续运行。
//   - false：ctx 已取消，事件源应尽快退出。
type ObservationSink func(ctx context.Context, obs Observation) bool

// EventSource 是后台持续采集外部信号的被动事件源，不持有 *[Engine]。
type EventSource interface {
	Run(ctx context.Context, emit ObservationSink) error
}

// EventSourceFunc 把普通函数适配为 [EventSource]。
type EventSourceFunc func(ctx context.Context, emit ObservationSink) error

// Run 调用 f 完成事件采集。
func (f EventSourceFunc) Run(ctx context.Context, emit ObservationSink) error {
	return f(ctx, emit)
}

// Model 是供主循环同步调用的推理模型端口。
type Model interface {
	Generate(ctx context.Context, req ThinkRequest) (*ThinkResponse, error)
}

// Toolset 是供主循环同步调用的工具集合端口。
//
// 幂等约定：不允许转后台（后台超时为 0）且具有副作用的工具，实现方必须自行保证幂等（例如使用去重 ID）；
// 前台超时或突发思考触发取消时，引擎只发送取消信号、不等待协程退出，并在工具结果中标注「副作用不确定」。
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

// TodoStore 定义统一持久化待办队列端口。
//
// 队列合并了原收件箱与任务卡片，仅 [TodoPending] 条目会驱动主循环继续调用模型。
type TodoStore interface {
	EnqueueObservation(ctx context.Context, obs Observation) (item TodoItem, newly bool, err error)
	CreateTodo(ctx context.Context, in TodoCreateInput) (TodoItem, error)
	UpdateTodo(ctx context.Context, in TodoUpdateInput) (TodoItem, error)
	ResolveTodo(ctx context.Context, in TodoResolveInput) (TodoItem, error)
	GetTodo(ctx context.Context, id string) (TodoItem, error)
	ListTodos(ctx context.Context, status TodoStatus) ([]TodoItem, error)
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

// Store 是 [Engine] 消费的组合存储端口，同时包含时间线与统一待办队列能力。
type Store interface {
	TimelineStore
	TodoStore
}

// CursorReader 读取某端点事件流上次保存的 SEP-3415 游标，供 MCP 适配层消费。
type CursorReader interface {
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
}

// JobStore 定义后台任务表持久化端口。
//
// [JobStore.CompleteJob] 与 [JobStore.InterruptRunningJobs] 必须在同一事务内更新任务状态并按需写入待办队列，
// 避免中途进程退出导致结果丢失或重启后重复投递。
type JobStore interface {
	CreateJob(ctx context.Context, in JobCreateInput) (Job, error)
	GetJob(ctx context.Context, id string) (Job, error)
	ListJobs(ctx context.Context, status JobStatus) ([]Job, error)
	CompleteJob(ctx context.Context, in JobCompleteInput) (job Job, newlyNotified bool, err error)
	InterruptRunningJobs(ctx context.Context, now time.Time) (jobs []Job, newlyNotified int, err error)
}

// CronStore 定义持久化定时唤醒表端口。
//
// [CronStore.FireDueCrons] 必须在同一事务内将到点条目标记为 [CronFired] 并写入统一待办队列，
// 避免中途进程退出导致到点事件丢失或重复产生待办。
type CronStore interface {
	ScheduleCron(ctx context.Context, in CronScheduleInput) (CronEntry, error)
	CancelCron(ctx context.Context, id string) (cancelled bool, err error)
	CancelCronsByTodo(ctx context.Context, todoID string) (cancelled int, err error)
	ListCrons(ctx context.Context, status CronStatus) ([]CronEntry, error)
	FireDueCrons(ctx context.Context, now time.Time) (CronFireResult, error)
}
