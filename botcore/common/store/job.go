package store

import (
	"encoding/json"
	"time"
)

// JobStatus 标识后台任务的生命周期状态。
type JobStatus string

const (
	// JobRunning 表示任务正在后台执行中。
	JobRunning JobStatus = "running"
	// JobCompleted 表示任务在后台正常完成。
	JobCompleted JobStatus = "completed"
	// JobFailed 表示任务在后台执行失败。
	JobFailed JobStatus = "failed"
	// JobTimedOut 表示任务因后台超时被取消，副作用不确定。
	JobTimedOut JobStatus = "timed_out"
	// JobCancelled 表示任务被模型主动取消，副作用不确定。
	JobCancelled JobStatus = "cancelled"
	// JobInterrupted 表示进程重启时原运行中任务已中断，副作用不确定。
	JobInterrupted JobStatus = "interrupted"
)

// Job 描述一条持久化的后台任务记录。
type Job struct {
	// ID 是后台任务唯一标识（如 J1）。
	ID string `json:"job_id"`
	// ToolCallID 是发起该后台任务的原始工具调用 ID。
	ToolCallID string `json:"tool_call_id"`
	// ToolName 是工具限定名。
	ToolName string `json:"tool_name"`
	// Arguments 是剥离超时控制参数后的工具调用参数 JSON。
	Arguments string `json:"arguments,omitempty"`
	// Status 是当前任务状态。
	Status JobStatus `json:"status"`
	// ForegroundTimeout 是生效的前台超时时长。
	ForegroundTimeout time.Duration `json:"foreground_timeout"`
	// BackgroundTimeout 是生效的后台超时时长；-1 表示不限时。
	BackgroundTimeout time.Duration `json:"background_timeout"`
	// Result 保存任务终态结果文本。
	Result string `json:"result,omitempty"`
	// IsError 标记终态结果是否为错误。
	IsError bool `json:"is_error,omitempty"`
	// CreatedAt 是任务记录创建时间。
	CreatedAt time.Time `json:"created_at"`
	// StartedBackgroundAt 是任务转入后台的时刻，后台超时从此开始计算。
	StartedBackgroundAt time.Time `json:"started_background_at"`
	// FinishedAt 是任务进入终态的时间。
	FinishedAt time.Time `json:"finished_at,omitempty"`
	// UpdatedAt 是记录最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// JobCreateInput 描述创建后台任务记录的入参。
type JobCreateInput struct {
	// ToolCallID 是原始工具调用 ID。
	ToolCallID string
	// ToolName 是工具限定名。
	ToolName string
	// Arguments 是剥离控制字段后的参数 JSON。
	Arguments string
	// ForegroundTimeout 是本次生效的前台超时。
	ForegroundTimeout time.Duration
	// BackgroundTimeout 是本次生效的后台超时（-1 表示不限时）。
	BackgroundTimeout time.Duration
	// Now 是转入后台的基准时间；零值由存储层填充当前 UTC 时间。
	Now time.Time
}

// JobTodoNotice 描述后台任务终态需要原子写入统一待办队列的通知内容。
type JobTodoNotice struct {
	// EventName 是待办事件名（如 job.completed / job.failed / job.timed_out / job.interrupted）。
	EventName string
	// Title 是待办简短标题。
	Title string
	// Detail 是待办详细 JSON 载荷。
	Detail json.RawMessage
}

// JobCompleteInput 描述把运行中后台任务推进到终态的入参。
type JobCompleteInput struct {
	// ID 是目标后台任务 ID。
	ID string
	// Status 是目标终态。
	Status JobStatus
	// Result 是终态文本结果。
	Result string
	// IsError 标记该终态结果是否为错误。
	IsError bool
	// FinishedAt 是进入终态的时刻。
	FinishedAt time.Time
	// Todo 非空时在同一事务内写入统一待办队列。
	Todo *JobTodoNotice
}
