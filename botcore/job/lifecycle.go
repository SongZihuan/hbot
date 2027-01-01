package job

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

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
// 锁顺序约定：始终先锁 execAttempt.mu，再锁 Manager.mu，避免死锁。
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
	// finalized 标记终态是否已被抢占提交，受 Manager.mu 保护。
	finalized bool
	// workerResult 保存工作协程结束后的真实结果；协程尚未结束时为 nil。受 Manager.mu 保护。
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

// startImmediateBackground 在 fg == 0 时立即占坑落盘并转入后台执行。
func (m *Manager) startImmediateBackground(ctx context.Context, resolved resolvedToolCall, invoke func(context.Context, llmcontract.ToolCall) (llmcontract.ToolResult, error)) llmcontract.ToolResult {
	jobCtx, jobCancel := context.WithCancel(ctx)
	handle, err := m.startBackground(ctx, jobStartInput{
		call:   resolved.call,
		fg:     resolved.fg,
		bg:     resolved.bg,
		cancel: jobCancel,
	})
	if err != nil {
		jobCancel()
		if errors.Is(err, errJobLimitExceeded) {
			return toolErrResult(resolved.call, fmt.Sprintf("无法转入后台：并发后台任务已达上限（%d），任务未执行。", m.maxJobs))
		}
		return toolErrResult(resolved.call, fmt.Sprintf("无法转入后台：%v", err))
	}
	go func() {
		res, callErr := invoke(jobCtx, resolved.call)
		jobCancel()
		m.finalizeWorkerResult(handle, normalizeToolResult(resolved.call, res, callErr))
	}()
	return runningReceipt(resolved.call, handle.job)
}

// runForegroundThenBackground 先等待前台完成、突发思考或前台超时；突发或超时后无缝转入后台且不取消任务。
func (m *Manager) runForegroundThenBackground(ctx context.Context, resolved resolvedToolCall, in ExecInput) ExecOutcome {
	jobCtx, jobCancel := context.WithCancel(ctx)
	attempt := &execAttempt{phase: phaseForeground, doneCh: make(chan struct{})}

	go func() {
		res, callErr := in.Invoke(jobCtx, resolved.call)
		result := normalizeToolResult(resolved.call, res, callErr)
		attempt.mu.Lock()
		if attempt.phase == phaseForeground {
			attempt.phase = phaseCompletedForeground
			attempt.result = result
			close(attempt.doneCh)
			attempt.mu.Unlock()
			return
		}
		handle := attempt.handle
		wasBG := attempt.phase == phaseBackground
		attempt.mu.Unlock()
		if wasBG && handle != nil {
			jobCancel()
			m.finalizeWorkerResult(handle, result)
		}
	}()

	timer := time.NewTimer(resolved.fg)
	defer timer.Stop()
	select {
	case <-attempt.doneCh:
		attempt.mu.Lock()
		res := attempt.result
		attempt.mu.Unlock()
		jobCancel()
		return ExecOutcome{Result: res, Urgent: HasUrgentSignal(in.UrgentCh)}
	case <-ctx.Done():
		attempt.mu.Lock()
		if attempt.phase == phaseCompletedForeground {
			res := attempt.result
			attempt.mu.Unlock()
			jobCancel()
			return ExecOutcome{Result: res}
		}
		attempt.phase = phaseAbortedForeground
		attempt.mu.Unlock()
		jobCancel()
		return ExecOutcome{Result: toolErrResult(resolved.call, "工具调用因引擎退出已取消，副作用不确定。")}
	case <-in.UrgentCh:
		res := m.promoteToBackground(ctx, attempt, jobStartInput{
			call:   resolved.call,
			fg:     resolved.fg,
			bg:     resolved.bg,
			cancel: jobCancel,
			reason: promoteUrgent,
		})
		return ExecOutcome{Result: res, Urgent: true}
	case <-timer.C:
		res := m.promoteToBackground(ctx, attempt, jobStartInput{
			call:   resolved.call,
			fg:     resolved.fg,
			bg:     resolved.bg,
			cancel: jobCancel,
			reason: promoteTimeout,
		})
		return ExecOutcome{Result: res, Urgent: HasUrgentSignal(in.UrgentCh)}
	}
}

// promoteToBackground 在前台定时器或突发思考触发时与前台完成互斥竞争，决定返回前台结果或后台回执。
func (m *Manager) promoteToBackground(ctx context.Context, attempt *execAttempt, in jobStartInput) llmcontract.ToolResult {
	attempt.mu.Lock()
	if attempt.phase == phaseCompletedForeground {
		res := attempt.result
		attempt.mu.Unlock()
		in.cancel()
		return res
	}
	handle, err := m.startBackground(ctx, in)
	if err != nil {
		attempt.phase = phaseAbortedForeground
		attempt.mu.Unlock()
		in.cancel()
		return promoteErrResult(in, err, m.maxJobs)
	}
	attempt.phase = phaseBackground
	attempt.handle = handle
	attempt.mu.Unlock()
	return runningReceiptForReason(in.call, handle.job, in.reason)
}

// startBackground 原子检查并发上限、持久化后台任务记录并在转后台时刻启动后台超时定时器。
func (m *Manager) startBackground(ctx context.Context, in jobStartInput) (*jobHandle, error) {
	m.mu.Lock()
	if m.isStoppingLocked() {
		m.mu.Unlock()
		return nil, errors.New("engine is shutting down")
	}
	if len(m.active)+m.reserved >= m.maxJobs {
		m.mu.Unlock()
		return nil, errJobLimitExceeded
	}
	m.reserved++
	m.dbWG.Add(1)
	m.mu.Unlock()

	now := time.Now().UTC()
	job, err := m.store.CreateJob(ctx, storecontract.JobCreateInput{
		ToolCallID:        in.call.ID,
		ToolName:          in.call.Name,
		Arguments:         string(in.call.Arguments),
		ForegroundTimeout: in.fg,
		BackgroundTimeout: in.bg,
		Now:               now,
	})
	m.dbWG.Done()
	m.mu.Lock()
	m.reserved--
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if m.isStoppingLocked() {
		m.mu.Unlock()
		return nil, errors.New("engine is shutting down")
	}
	handle := &jobHandle{job: job, bg: in.bg, cancel: in.cancel}
	if in.bg > 0 {
		handle.timer = time.AfterFunc(in.bg, func() {
			m.finalizeBackground(jobFinishInput{
				handle:  handle,
				status:  storecontract.JobTimedOut,
				content: fmt.Sprintf("后台任务 %s 超时（%s），已取消，副作用不确定。", handle.job.ID, in.bg),
				isError: true,
			})
			in.cancel()
		})
	}
	m.active[job.ID] = handle
	m.mu.Unlock()
	m.emitJob(job)
	return handle, nil
}

// finalizeWorkerResult 将后台执行协程的结果提交为 completed 或 failed。
func (m *Manager) finalizeWorkerResult(handle *jobHandle, res llmcontract.ToolResult) {
	status := storecontract.JobCompleted
	if res.IsError {
		status = storecontract.JobFailed
	}
	// 先记下协程结果：若后台超时已抢占终态但落盘失败，可用它补写真实结果。
	m.mu.Lock()
	handle.workerResult = &jobFinishInput{handle: handle, status: status, content: res.Content, isError: res.IsError}
	m.mu.Unlock()
	m.finalizeBackground(jobFinishInput{
		handle:  handle,
		status:  status,
		content: res.Content,
		isError: res.IsError,
	})
}

// finalizeBackground 原子抢占任务终态并持久化，成功后唤醒主循环。
//
// 引擎退出期间（[Manager.isStoppingLocked] 为 true）跳过落盘，保留 running 状态以便下次重启恢复中断事件。
func (m *Manager) finalizeBackground(in jobFinishInput) {
	m.mu.Lock()
	if m.isStoppingLocked() || in.handle.finalized {
		m.mu.Unlock()
		return
	}
	in.handle.finalized = true
	if in.handle.timer != nil {
		in.handle.timer.Stop()
	}
	delete(m.active, in.handle.job.ID)
	m.dbWG.Add(1)
	m.mu.Unlock()
	defer m.dbWG.Done()

	finished := in.handle.job
	finished.Status = in.status
	finished.Result = in.content
	finished.IsError = in.isError
	finished.FinishedAt = time.Now().UTC()
	notice := jobTodoNotice(finished)
	_, newly, err := m.store.CompleteJob(context.Background(), storecontract.JobCompleteInput{
		ID:         finished.ID,
		Status:     in.status,
		Result:     in.content,
		IsError:    in.isError,
		FinishedAt: finished.FinishedAt,
		Todo:       &notice,
	})
	if err != nil {
		m.logger.Error("job: complete background job failed", "job_id", finished.ID, "status", in.status, "err", err)
		m.recoverFailedFinish(in)
		return
	}
	// 后台任务结果入队后的 todo_in 由主循环读取待办时补记。
	m.emitJob(finished)
	if newly {
		m.signalWake()
	}
}

// recoverFailedFinish 处理终态落盘失败。
//
// 存储中任务已是终态时（例如任务状态已提交、只是通知转发失败），不再把句柄放回活跃表，
// 缺失的通知由下次启动时的补投修复。任务仍为 running 时把句柄放回活跃表，允许 job__cancel 管理；
// 若此时是后台超时落盘失败且工作协程已经结束，则改用协程的真实结果补写一次。
func (m *Manager) recoverFailedFinish(in jobFinishInput) {
	stored, getErr := m.store.GetJob(context.Background(), in.handle.job.ID)
	terminal := getErr == nil && stored.Status != storecontract.JobRunning
	if terminal {
		m.emitJob(stored)
	}

	m.mu.Lock()
	if terminal || m.shuttingDown {
		m.mu.Unlock()
		return
	}
	var retry *jobFinishInput
	if in.status == storecontract.JobTimedOut && in.handle.workerResult != nil {
		r := *in.handle.workerResult
		retry = &r
	}
	// 重试前必须释放终态抢占标记，否则 finalizeBackground 会直接返回。
	in.handle.finalized = false
	if retry == nil {
		m.active[in.handle.job.ID] = in.handle
	}
	m.mu.Unlock()
	if retry != nil {
		m.finalizeBackground(*retry)
	}
}
