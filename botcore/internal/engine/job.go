package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// defaultMaxBackgroundJobs 是未配置 MaxBackgroundJobs 时的默认并发后台任务上限。
	defaultMaxBackgroundJobs = 8
	// jobSource 是后台任务事件写入统一待办队列时的 source 标识。
	jobSource = "job"
)

// errJobLimitExceeded 表示并发后台任务已达上限。
var errJobLimitExceeded = errors.New("background job concurrency limit exceeded")

// jobManager 负责工具的前后台超时执行、并发上限控制、重启恢复及内置 job__* 工具集。
type jobManager struct {
	// store 是后台任务持久化端口。
	store storecontract.JobStore
	// maxJobs 是允许同时运行的后台任务上限。
	maxJobs int
	// fgTimeout 是内置 job__* 工具的前台超时。
	fgTimeout time.Duration
	// onWake 在后台任务结果或中断事件成功入队后唤醒主循环。
	onWake func()
	// logger 是结构化日志器。
	logger *slog.Logger
	// engine 用于记录后台任务状态与因此产生的待办。
	engine *Engine

	// mu 保护 active、reserved、shuttingDown 与 runCtx。
	mu sync.Mutex
	// runCtx 是当前 [Engine.Run] 生命周期上下文，用于区分引擎退出与单任务取消。
	runCtx context.Context
	// active 保存当前运行中的后台任务句柄。
	active map[string]*jobHandle
	// reserved 记录正在检查持久化创建中的占位数量，防止并发超限。
	reserved int
	// shuttingDown 标记主循环正在退出，不再提交新终态或创建新任务。
	shuttingDown bool
	// recovering 标记新一轮运行已开始但尚未完成重启恢复；期间旧工作协程不得提交终态。
	recovering bool
	// dbWG 跟踪进行中的存储事务，供退出前等待，不等待外部工具协程退出。
	dbWG sync.WaitGroup
}

// newJobManager 构造 [jobManager]。
func newJobManager(store storecontract.JobStore, maxJobs int, fgTimeout time.Duration, logger *slog.Logger) *jobManager {
	if maxJobs <= 0 {
		maxJobs = defaultMaxBackgroundJobs
	}
	if fgTimeout <= 0 {
		fgTimeout = defaultActionTimeout
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &jobManager{
		store:     store,
		maxJobs:   maxJobs,
		fgTimeout: fgTimeout,
		logger:    logger,
		active:    make(map[string]*jobHandle),
	}
}

// setWakeCallback 绑定后台事件入队后的主循环唤醒回调。
func (m *jobManager) setWakeCallback(fn func()) {
	m.onWake = fn
}

// resetForRun 在每次 [Engine.Run] 启动时记录本次运行上下文，并进入恢复阶段。
//
// 退出标记要等 [jobManager.endRecovery] 在重启恢复完成后才清除，避免上一轮被取消的工作协程
// 在恢复之前把残留 running 任务写成 completed 或 failed，导致无法产生中断事件。
func (m *jobManager) resetForRun(ctx context.Context) {
	m.mu.Lock()
	m.runCtx = ctx
	m.recovering = true
	m.mu.Unlock()
}

// endRecovery 在重启恢复完成后结束恢复阶段，允许后台任务提交终态。
func (m *jobManager) endRecovery() {
	m.mu.Lock()
	m.recovering = false
	m.shuttingDown = false
	m.mu.Unlock()
}

// isStoppingLocked 判断引擎是否正在退出（调用方须持有 m.mu）。
func (m *jobManager) isStoppingLocked() bool {
	return m.shuttingDown || m.recovering || (m.runCtx != nil && m.runCtx.Err() != nil)
}

// recoverInterrupted 在启动时将残留 running 后台任务标记为已中断并原子写入待办队列。
func (m *jobManager) recoverInterrupted(ctx context.Context) error {
	interrupted, newly, err := m.store.InterruptRunningJobs(ctx, time.Now().UTC())
	m.noteJobs(interrupted)
	if err != nil {
		return fmt.Errorf("engine: recover interrupted jobs: %w", err)
	}
	if len(interrupted) > 0 {
		m.logger.Warn("engine: recovered interrupted background jobs", "count", len(interrupted), "newly_notified", newly)
	}
	if newly > 0 && m.onWake != nil {
		m.onWake()
	}
	return nil
}

// shutdown 取消全部运行中后台任务并等待在途存储事务完成，不等待工具协程退出。
func (m *jobManager) shutdown() {
	m.mu.Lock()
	m.shuttingDown = true
	cancels := make([]context.CancelFunc, 0, len(m.active))
	for id, h := range m.active {
		if h.timer != nil {
			h.timer.Stop()
		}
		if h.cancel != nil {
			cancels = append(cancels, h.cancel)
		}
		delete(m.active, id)
	}
	m.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	m.dbWG.Wait()
}

// execute 按有效超时策略执行单个工具调用并保证返回结果与 tool_call_id 配对。
func (m *jobManager) execute(ctx context.Context, call llmcontract.ToolCall, ts Toolset, policy llmcontract.ToolTimeoutPolicy) llmcontract.ToolResult {
	return m.executeTool(ctx, toolExecInput{
		call:    call,
		toolset: ts,
		policy:  policy,
	}).result
}

// executeTool 按有效超时策略与突发思考信号执行单个工具调用，并返回配对结果与是否触发突发标记。
func (m *jobManager) executeTool(ctx context.Context, in toolExecInput) execOutcome {
	resolved, err := resolveToolCall(in.call, toolSpecByName(in.toolset, in.call.Name), in.policy)
	if err != nil {
		return execOutcome{result: toolErrResult(in.call, err.Error())}
	}
	if resolved.bg == 0 {
		return m.runForegroundOnly(ctx, resolved, in)
	}
	if resolved.fg == 0 {
		return execOutcome{
			result: m.startImmediateBackground(ctx, resolved, in.toolset),
			urgent: hasUrgentSignal(in.urgentCh),
		}
	}
	return m.runForegroundThenBackground(ctx, resolved, in)
}

// startImmediateBackground 在 fg == 0 时立即占坑落盘并转入后台执行。
func (m *jobManager) startImmediateBackground(ctx context.Context, resolved resolvedToolCall, ts Toolset) llmcontract.ToolResult {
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
		res, callErr := ts.Call(jobCtx, resolved.call)
		jobCancel()
		m.finalizeWorkerResult(handle, normalizeToolResult(resolved.call, res, callErr))
	}()
	return runningReceipt(resolved.call, handle.job)
}

// runForegroundThenBackground 先等待前台完成、突发思考或前台超时；突发或超时后无缝转入后台且不取消任务。
func (m *jobManager) runForegroundThenBackground(ctx context.Context, resolved resolvedToolCall, in toolExecInput) execOutcome {
	jobCtx, jobCancel := context.WithCancel(ctx)
	attempt := &execAttempt{phase: phaseForeground, doneCh: make(chan struct{})}

	go func() {
		res, callErr := in.toolset.Call(jobCtx, resolved.call)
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
		return execOutcome{result: res, urgent: hasUrgentSignal(in.urgentCh)}
	case <-ctx.Done():
		attempt.mu.Lock()
		if attempt.phase == phaseCompletedForeground {
			res := attempt.result
			attempt.mu.Unlock()
			jobCancel()
			return execOutcome{result: res}
		}
		attempt.phase = phaseAbortedForeground
		attempt.mu.Unlock()
		jobCancel()
		return execOutcome{result: toolErrResult(resolved.call, "工具调用因引擎退出已取消，副作用不确定。")}
	case <-in.urgentCh:
		res := m.promoteToBackground(ctx, attempt, jobStartInput{
			call:   resolved.call,
			fg:     resolved.fg,
			bg:     resolved.bg,
			cancel: jobCancel,
			reason: promoteUrgent,
		})
		return execOutcome{result: res, urgent: true}
	case <-timer.C:
		res := m.promoteToBackground(ctx, attempt, jobStartInput{
			call:   resolved.call,
			fg:     resolved.fg,
			bg:     resolved.bg,
			cancel: jobCancel,
			reason: promoteTimeout,
		})
		return execOutcome{result: res, urgent: hasUrgentSignal(in.urgentCh)}
	}
}

// promoteToBackground 在前台定时器或突发思考触发时与前台完成互斥竞争，决定返回前台结果或后台回执。
func (m *jobManager) promoteToBackground(ctx context.Context, attempt *execAttempt, in jobStartInput) llmcontract.ToolResult {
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
func (m *jobManager) startBackground(ctx context.Context, in jobStartInput) (*jobHandle, error) {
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
	m.noteJobs([]storecontract.Job{job})
	return handle, nil
}

// finalizeWorkerResult 将后台执行协程的结果提交为 completed 或 failed。
func (m *jobManager) finalizeWorkerResult(handle *jobHandle, res llmcontract.ToolResult) {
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
// 引擎退出期间（[jobManager.isStoppingLocked] 为 true）跳过落盘，保留 running 状态以便下次重启恢复中断事件。
func (m *jobManager) finalizeBackground(in jobFinishInput) {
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
		m.logger.Error("engine: complete background job failed", "job_id", finished.ID, "status", in.status, "err", err)
		m.recoverFailedFinish(in)
		return
	}
	m.noteJobFinished(finished)
	if newly && m.onWake != nil {
		m.onWake()
	}
}
