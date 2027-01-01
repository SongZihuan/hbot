package engine

import (
	"context"
	"sync"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// jobReceipt 是工具转入后台时立即返回给模型的运行中回执。
type jobReceipt struct {
	// JobID 是新创建的后台任务 ID。
	JobID string `json:"job_id"`
	// Status 固定为 running。
	Status storecontract.JobStatus `json:"status"`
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
	result llmcontract.ToolResult
	// handle 保存转入后台后的活跃句柄。
	handle *jobHandle
	// doneCh 在前台完成时关闭以唤醒等待方。
	doneCh chan struct{}
}

// jobHandle 保存单个运行中后台任务的内存控制句柄。
type jobHandle struct {
	// job 是持久化后的任务快照。
	job storecontract.Job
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
	call llmcontract.ToolCall
	// spec 是目标工具定义，用于判断工具自身是否已声明超时同名参数。
	spec llmcontract.ToolSpec
	// invoke 是底层工具的实际调用函数。
	invoke func(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error)
	// policy 是该工具生效的前后台超时策略。
	policy llmcontract.ToolTimeoutPolicy
	// urgentCh 为前台工具执行期间的突发思考广播通道；非前台批量执行或单测直调时可为 nil。
	urgentCh <-chan struct{}
}

// execOutcome 汇总单次工具执行的结果与突发打断标记。
type execOutcome struct {
	// result 是按 tool_call_id 配对的工具结果。
	result llmcontract.ToolResult
	// urgent 为 true 表示本次执行期间已触发突发思考，同一步剩余未执行工具应跳过并写配对结果。
	urgent bool
}

// jobStartInput 汇总创建并登记后台任务所需的参数。
type jobStartInput struct {
	// call 是已剥离超时控制参数的工具调用。
	call llmcontract.ToolCall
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
	status storecontract.JobStatus
	// content 是结果文本。
	content string
	// isError 标记是否为错误。
	isError bool
}
