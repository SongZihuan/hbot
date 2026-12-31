package engine

import (
	"context"
	"encoding/json"
	"sync"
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
	// JobCancelled 表示任务被模型通过 job__cancel 主动取消，副作用不确定。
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

// jobReceipt 是工具转入后台时立即返回给模型的运行中回执。
type jobReceipt struct {
	// JobID 是新创建的后台任务 ID。
	JobID string `json:"job_id"`
	// Status 固定为 running。
	Status JobStatus `json:"status"`
	// ToolName 是转入后台的工具名。
	ToolName string `json:"tool_name"`
	// BackgroundTimeout 是生效的后台超时描述（或 unlimited(-1)）。
	BackgroundTimeout string `json:"background_timeout"`
	// Message 提示模型完成后将作为新事件通知。
	Message string `json:"message"`
}

// execPhase 表示前台转后台协调器的当前状态。
type execPhase int

const (
	// phaseForeground 表示调用仍在等待前台完成或前台超时。
	phaseForeground execPhase = iota
	// phaseCompletedForeground 表示调用已在前台完成并产生最终结果。
	phaseCompletedForeground
	// phaseBackground 表示调用已正式转入后台并取得回执。
	phaseBackground
	// phaseAbortedForeground 表示前台超时时转后台失败，调用已取消。
	phaseAbortedForeground
)

// execAttempt 协调单次工具调用的前台完成与转后台竞态。
//
// 锁顺序约定：始终先锁 execAttempt.mu，再锁 jobManager.mu，避免死锁。
type execAttempt struct {
	// mu 保护 phase、result 与 handle。
	mu sync.Mutex
	// phase 记录当前阶段。
	phase execPhase
	// result 保存前台完成时的最终工具结果。
	result ToolResult
	// handle 保存转入后台后的活跃句柄。
	handle *jobHandle
	// doneCh 在前台完成时关闭以唤醒等待方。
	doneCh chan struct{}
}

// jobHandle 保存单个运行中后台任务的内存控制句柄。
type jobHandle struct {
	// job 是持久化后的任务快照。
	job Job
	// bg 是生效的后台超时（-1 表示不限时）。
	bg time.Duration
	// cancel 取消后台任务上下文。
	cancel context.CancelFunc
	// timer 是后台超时定时器；不限时时为 nil。
	timer *time.Timer
	// finalized 标记终态是否已被抢占提交，受 jobManager.mu 保护。
	finalized bool
	// workerResult 保存工作协程结束后的真实结果；协程尚未结束时为 nil。受 jobManager.mu 保护。
	workerResult *jobFinishInput
}

// jobNoticeSyncer 由可选的任务存储实现，用于在启动时把终态任务通知幂等补投到待办队列。
type jobNoticeSyncer interface {
	SyncJobNotices(ctx context.Context) (newly int, err error)
}

// promoteReason 标识前台工具转入后台的触发原因。
type promoteReason int

const (
	// promoteTimeout 表示前台执行超过前台超时时长而转入后台。
	promoteTimeout promoteReason = iota
	// promoteUrgent 表示前台工具执行期间收到新事件触发突发思考而立即转入后台。
	promoteUrgent
)

// toolExecInput 汇总执行单个工具调用所需的上下文参数与突发思考信号通道。
type toolExecInput struct {
	// call 是待执行的工具调用。
	call ToolCall
	// toolset 是解析后的目标工具集。
	toolset Toolset
	// policy 是该工具生效的前后台超时策略。
	policy ToolTimeoutPolicy
	// urgentCh 为前台工具执行期间的突发思考广播通道；非前台批量执行或单测直调时可为 nil。
	urgentCh <-chan struct{}
}

// execOutcome 汇总单次工具执行的结果与突发打断标记。
type execOutcome struct {
	// result 是按 tool_call_id 配对的工具结果。
	result ToolResult
	// urgent 为 true 表示本次执行期间已触发突发思考，同一步剩余未执行工具应跳过并写配对结果。
	urgent bool
}

// jobStartInput 汇总创建并登记后台任务所需的参数。
type jobStartInput struct {
	// call 是已剥离超时控制参数的工具调用。
	call ToolCall
	// fg 是生效的前台超时。
	fg time.Duration
	// bg 是生效的后台超时。
	bg time.Duration
	// cancel 是该任务对应的取消函数。
	cancel context.CancelFunc
	// reason 标识本次转入后台是由前台超时还是突发思考触发。
	reason promoteReason
}

// jobFinishInput 汇总结束后台任务时的终态信息。
type jobFinishInput struct {
	// handle 是目标运行中句柄。
	handle *jobHandle
	// status 是目标终态。
	status JobStatus
	// content 是结果文本。
	content string
	// isError 标记是否为错误。
	isError bool
}
