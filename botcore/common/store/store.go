package store

import (
	"context"
	"time"
)

// TimelineStore 定义时间线与滚动摘要持久化契约接口。
type TimelineStore interface {
	AppendTimeline(ctx context.Context, msg TimelineMessage) (int64, error)
	ListActiveTimeline(ctx context.Context, limit int) ([]TimelineMessage, error)
	CompactTimeline(ctx context.Context, upToID int64, sum TimelineSummary) error
	LoadSummary(ctx context.Context) (*TimelineSummary, error)
}

// TodoStore 定义统一持久化待办队列契约接口。
//
// 仅 [TodoPending] 条目会驱动主循环继续调用模型。
type TodoStore interface {
	EnqueueObservation(ctx context.Context, obs ObservationRecord) (item TodoItem, newly bool, err error)
	CreateTodo(ctx context.Context, in TodoCreateInput) (TodoItem, error)
	UpdateTodo(ctx context.Context, in TodoUpdateInput) (TodoItem, error)
	ResolveTodo(ctx context.Context, in TodoResolveInput) (TodoItem, error)
	GetTodo(ctx context.Context, id string) (TodoItem, error)
	ListTodos(ctx context.Context, status TodoStatus) ([]TodoItem, error)
}

// MemoryStore 定义长期记忆文档持久化契约接口。
type MemoryStore interface {
	ReadMemory(ctx context.Context, name string, names []string) (string, error)
	WriteMemory(ctx context.Context, name, content string) (string, error)
	EditMemory(ctx context.Context, in MemoryEditInput) (string, error)
	AppendMemory(ctx context.Context, name, content string) (string, error)
	SearchMemory(ctx context.Context, query string, limit int) ([]MemoryHit, error)
	ListMemory(ctx context.Context) ([]string, error)
	DeleteMemory(ctx context.Context, name string) (string, error)
}

// Store 是组合存储契约接口，同时包含时间线与统一待办队列能力。
type Store interface {
	TimelineStore
	TodoStore
}

// CursorReader 读取某端点事件流上次保存的游标。
type CursorReader interface {
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
}

// JobStore 定义后台任务表持久化契约接口。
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

// CronStore 定义持久化定时唤醒表契约接口。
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
