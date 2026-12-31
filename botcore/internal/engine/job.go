package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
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
	store JobStore
	// maxJobs 是允许同时运行的后台任务上限。
	maxJobs int
	// fgTimeout 是内置 job__* 工具的前台超时。
	fgTimeout time.Duration
	// onWake 在后台任务结果或中断事件成功入队后唤醒主循环。
	onWake func()
	// logger 是结构化日志器。
	logger *slog.Logger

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
func newJobManager(store JobStore, maxJobs int, fgTimeout time.Duration, logger *slog.Logger) *jobManager {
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

// recoverInterrupted 在启动时将残留 running 后台任务标记为已中断并原子写入待办队列，
// 并在任务存储支持时补投此前未能送达待办队列的终态通知。
func (m *jobManager) recoverInterrupted(ctx context.Context) error {
	interrupted, newly, err := m.store.InterruptRunningJobs(ctx, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("engine: recover interrupted jobs: %w", err)
	}
	if len(interrupted) > 0 {
		m.logger.Warn("engine: recovered interrupted background jobs", "count", len(interrupted), "newly_notified", newly)
	}
	if syncer, ok := m.store.(jobNoticeSyncer); ok {
		n, err := syncer.SyncJobNotices(ctx)
		if err != nil {
			return fmt.Errorf("engine: sync background job notices: %w", err)
		}
		newly += n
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
func (m *jobManager) execute(ctx context.Context, call ToolCall, ts Toolset, policy ToolTimeoutPolicy) ToolResult {
	resolved, err := resolveToolCall(call, toolSpecByName(ts, call.Name), policy)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if resolved.bg == 0 {
		return m.runForegroundOnly(ctx, resolved, ts)
	}
	if resolved.fg == 0 {
		return m.startImmediateBackground(ctx, resolved, ts)
	}
	return m.runForegroundThenBackground(ctx, resolved, ts)
}

// runForegroundOnly 在禁止转后台（bg == 0）时同步执行工具。
func (m *jobManager) runForegroundOnly(ctx context.Context, resolved resolvedToolCall, ts Toolset) ToolResult {
	callCtx, cancel := context.WithTimeout(ctx, resolved.fg)
	defer cancel()
	res, err := ts.Call(callCtx, resolved.call)
	if ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) && (err != nil || res.IsError) {
		return toolErrResult(resolved.call, fmt.Sprintf("工具执行前台超时（%s），已取消，副作用不确定。", resolved.fg))
	}
	return normalizeToolResult(resolved.call, res, err)
}

// startImmediateBackground 在 fg == 0 时立即占坑落盘并转入后台执行。
func (m *jobManager) startImmediateBackground(ctx context.Context, resolved resolvedToolCall, ts Toolset) ToolResult {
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

// runForegroundThenBackground 先等待前台超时，超时后无缝转入后台且不取消任务。
func (m *jobManager) runForegroundThenBackground(ctx context.Context, resolved resolvedToolCall, ts Toolset) ToolResult {
	jobCtx, jobCancel := context.WithCancel(ctx)
	attempt := &execAttempt{phase: phaseForeground, doneCh: make(chan struct{})}

	go func() {
		res, callErr := ts.Call(jobCtx, resolved.call)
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
		return res
	case <-ctx.Done():
		attempt.mu.Lock()
		if attempt.phase == phaseCompletedForeground {
			res := attempt.result
			attempt.mu.Unlock()
			jobCancel()
			return res
		}
		attempt.phase = phaseAbortedForeground
		attempt.mu.Unlock()
		jobCancel()
		return toolErrResult(resolved.call, "工具调用因引擎退出已取消，副作用不确定。")
	case <-timer.C:
		return m.promoteToBackground(ctx, attempt, jobStartInput{
			call:   resolved.call,
			fg:     resolved.fg,
			bg:     resolved.bg,
			cancel: jobCancel,
		})
	}
}

// promoteToBackground 在前台定时器触发时与前台完成互斥竞争，决定返回前台结果或后台回执。
func (m *jobManager) promoteToBackground(ctx context.Context, attempt *execAttempt, in jobStartInput) ToolResult {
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
		if errors.Is(err, errJobLimitExceeded) {
			return toolErrResult(in.call, fmt.Sprintf("工具执行前台超时（%s），但并发后台任务已达上限（%d），已取消，副作用不确定。", in.fg, m.maxJobs))
		}
		return toolErrResult(in.call, fmt.Sprintf("工具执行前台超时（%s），转后台失败（%v），已取消，副作用不确定。", in.fg, err))
	}
	attempt.phase = phaseBackground
	attempt.handle = handle
	attempt.mu.Unlock()
	return runningReceipt(in.call, handle.job)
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
	job, err := m.store.CreateJob(ctx, JobCreateInput{
		ToolCallID:        in.call.ID,
		ToolName:          in.call.Name,
		Arguments:         string(in.call.Arguments),
		ForegroundTimeout: in.fg,
		BackgroundTimeout: in.bg,
		Now:               now,
	})
	m.dbWG.Done()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.reserved--
	if err != nil {
		return nil, err
	}
	if m.isStoppingLocked() {
		return nil, errors.New("engine is shutting down")
	}
	handle := &jobHandle{job: job, bg: in.bg, cancel: in.cancel}
	if in.bg > 0 {
		handle.timer = time.AfterFunc(in.bg, func() {
			// 先抢占 timed_out 终态，再取消工作协程，避免协程因取消先写入 failed 或 completed。
			m.finalizeBackground(jobFinishInput{
				handle:  handle,
				status:  JobTimedOut,
				content: fmt.Sprintf("后台任务 %s 超时（%s），已取消，副作用不确定。", handle.job.ID, in.bg),
				isError: true,
			})
			in.cancel()
		})
	}
	m.active[job.ID] = handle
	return handle, nil
}

// finalizeWorkerResult 将后台执行协程的结果提交为 completed 或 failed。
func (m *jobManager) finalizeWorkerResult(handle *jobHandle, res ToolResult) {
	status := JobCompleted
	if res.IsError {
		status = JobFailed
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
	_, newly, err := m.store.CompleteJob(context.Background(), JobCompleteInput{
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
	if newly && m.onWake != nil {
		m.onWake()
	}
}

// toolSpecByName 返回工具集中名为 name 的工具定义；未找到时返回零值定义。
func toolSpecByName(ts Toolset, name string) ToolSpec {
	for _, spec := range ts.ListTools() {
		if spec.Name == name {
			return spec
		}
	}
	return ToolSpec{}
}
