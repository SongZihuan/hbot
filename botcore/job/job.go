package job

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
	// defaultMaxBackgroundJobs 是未配置 MaxJobs 时的默认并发后台任务上限。
	defaultMaxBackgroundJobs = 8
	// jobSource 是后台任务事件写入统一待办队列时的 source 标识。
	jobSource = "job"
)

// errJobLimitExceeded 表示并发后台任务已达上限。
var errJobLimitExceeded = errors.New("background job concurrency limit exceeded")

// Options 配置 [Manager] 的并发上限与外部通知通道。
type Options struct {
	// MaxJobs 是允许同时运行的后台任务上限；<=0 时默认 8。
	MaxJobs int
	// WakeCh 可选；后台任务完成或中断事件入队后非阻塞投递唤醒信号。
	WakeCh chan<- struct{}
	// Events 可选；记录后台任务状态变化事件。
	Events llmcontract.EventSink
	// Logger 是结构化日志器；为空时使用 slog.Default。
	Logger *slog.Logger
}

// ExecInput 汇总执行单个工具调用所需的上下文参数与突发思考信号通道。
type ExecInput struct {
	// Call 是待执行的工具调用。
	Call llmcontract.ToolCall
	// Spec 是目标工具定义，用于判断工具自身是否已声明超时同名参数。
	Spec llmcontract.ToolSpec
	// Invoke 是底层工具的实际调用函数。
	Invoke func(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error)
	// Policy 是该工具生效的前后台超时策略。
	Policy llmcontract.ToolTimeoutPolicy
	// UrgentCh 为前台工具执行期间的突发思考广播通道；非前台批量执行或单测直调时可为 nil。
	UrgentCh <-chan struct{}
}

// ExecOutcome 汇总单次工具执行的结果与突发打断标记。
type ExecOutcome struct {
	// Result 是按 tool_call_id 配对的工具结果。
	Result llmcontract.ToolResult
	// Urgent 为 true 表示本次执行期间已触发突发思考，同一步剩余未执行工具应跳过并写配对结果。
	Urgent bool
}

// Manager 负责工具的前后台超时执行、并发上限控制、重启恢复及内置 job__* 工具集。
type Manager struct {
	// store 是后台任务持久化端口。
	store storecontract.JobStore
	// maxJobs 是允许同时运行的后台任务上限。
	maxJobs int
	// wakeCh 在后台任务结果或中断事件成功入队后非阻塞通知上层主循环。
	wakeCh chan<- struct{}
	// events 是可选的后台事件接收槽。
	events llmcontract.EventSink
	// logger 是结构化日志器。
	logger *slog.Logger

	// mu 保护 active、reserved、shuttingDown、recovering 与 runCtx。
	mu sync.Mutex
	// runCtx 是当前主循环生命周期上下文，用于区分引擎退出与单任务取消。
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

// New 构造 [Manager]。
func New(store storecontract.JobStore, opts Options) *Manager {
	if opts.MaxJobs <= 0 {
		opts.MaxJobs = defaultMaxBackgroundJobs
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Manager{
		store:   store,
		maxJobs: opts.MaxJobs,
		wakeCh:  opts.WakeCh,
		events:  opts.Events,
		logger:  opts.Logger,
		active:  make(map[string]*jobHandle),
	}
}

// signalWake 非阻塞向外部唤醒通道发送信号。
func (m *Manager) signalWake() {
	if m.wakeCh == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// emitJob 通过事件槽记录一条后台任务状态变化事件。
func (m *Manager) emitJob(job storecontract.Job) {
	if m.events == nil {
		return
	}
	m.events.Emit("job_status",
		slog.String("job_id", job.ID),
		slog.String("tool_call_id", job.ToolCallID),
		slog.String("tool_name", job.ToolName),
		slog.String("status", string(job.Status)),
	)
}

// ResetForRun 在每次主循环启动时记录本次运行上下文，并进入恢复阶段。
//
// 退出标记要等 [Manager.EndRecovery] 在重启恢复完成后才清除，避免上一轮被取消的工作协程
// 在恢复之前把残留 running 任务写成 completed 或 failed，导致无法产生中断事件。
func (m *Manager) ResetForRun(ctx context.Context) {
	m.mu.Lock()
	m.runCtx = ctx
	m.recovering = true
	m.mu.Unlock()
}

// EndRecovery 在重启恢复完成后结束恢复阶段，允许后台任务提交终态。
func (m *Manager) EndRecovery() {
	m.mu.Lock()
	m.recovering = false
	m.shuttingDown = false
	m.mu.Unlock()
}

// isStoppingLocked 判断引擎是否正在退出（调用方须持有 m.mu）。
func (m *Manager) isStoppingLocked() bool {
	return m.shuttingDown || m.recovering || (m.runCtx != nil && m.runCtx.Err() != nil)
}

// RecoverInterrupted 在启动时将残留 running 后台任务标记为已中断并原子写入待办队列。
// 返回被中断的任务列表，供上层补记运行事件。
func (m *Manager) RecoverInterrupted(ctx context.Context) ([]storecontract.Job, error) {
	interrupted, newly, err := m.store.InterruptRunningJobs(ctx, time.Now().UTC())
	if err != nil {
		return interrupted, fmt.Errorf("job: recover interrupted jobs: %w", err)
	}
	if len(interrupted) > 0 {
		m.logger.Warn("job: recovered interrupted background jobs", "count", len(interrupted), "newly_notified", newly)
	}
	if newly > 0 {
		m.signalWake()
	}
	return interrupted, nil
}

// Shutdown 取消全部运行中后台任务并等待在途存储事务完成，不等待工具协程退出。
func (m *Manager) Shutdown() {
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

// Execute 按有效超时策略与突发思考信号执行单个工具调用，并返回配对结果与是否触发突发标记。
func (m *Manager) Execute(ctx context.Context, in ExecInput) ExecOutcome {
	resolved, err := resolveToolCall(in.Call, in.Spec, in.Policy)
	if err != nil {
		return ExecOutcome{Result: toolErrResult(in.Call, err.Error())}
	}
	if resolved.bg == 0 {
		return m.runForegroundOnly(ctx, resolved, in)
	}
	if resolved.fg == 0 {
		return ExecOutcome{
			Result: m.startImmediateBackground(ctx, resolved, in.Invoke),
			Urgent: HasUrgentSignal(in.UrgentCh),
		}
	}
	return m.runForegroundThenBackground(ctx, resolved, in)
}
