package botcore

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/job"
	"github.com/SongZihuan/hbot/botcore/memory"
	"github.com/SongZihuan/hbot/botcore/timeline"
	"github.com/SongZihuan/hbot/botcore/todo"
)

const (
	// defaultRetryBackoff 是未配置 retryBackoff 时的基础失败退避时长。
	defaultRetryBackoff = time.Second
	// maxBackoffShift 限制指数退避移位上限（最高 16 倍基础退避）。
	maxBackoffShift = 4
)

// runner 是同步常驻主循环运行时，在 [newRunner] 时完成装配，
// 由 [runner.start] 完成启动恢复与事件源拉起，并由 [runner.loop] 驱动统一待办队列。
type runner struct {
	// cfg 是已填充默认值的基础运行参数。
	cfg runnerConfig
	// defaultToolPolicy 是未显式声明超时策略的外部/MCP 工具的默认策略。
	defaultToolPolicy llmcontract.ToolTimeoutPolicy
	// sources 是按名称注册的后台事件源集合。
	sources map[string]mcpcontract.EventSource
	// model 是必填推理模型端口。
	model llmcontract.Model
	// toolsets 是按名称注册的全部工具集（含自动挂载的内置工具集）。
	toolsets map[string]toolset
	// memory 是可选的长期记忆服务，同时实现内置 memory__* 工具集。
	memory *memory.Service
	// todo 是统一待办队列服务，同时实现内置 todo__* 工具集。
	todo *todo.Service
	// jobs 是后台任务管理器，同时实现内置 job__* 工具集。
	jobs *job.Manager
	// cron 是定时唤醒调度器，同时实现内置 cron__* 工具集。
	cron *cron.Manager
	// timeline 是时间线与上下文管理器。
	timeline *timeline.Manager
	// logger 是结构化日志器。
	logger *slog.Logger
	// runLog 是可选的结构化运行日志。
	runLog llmcontract.RunLogSink
	// roundSeq 是本进程内递增的轮次序号。
	roundSeq uint64
	// roundID 保存当前轮次编号，供同轮事件串联。
	roundID atomic.Value
	// lastSystem 是最近一次已写入运行日志的系统提示词全文。
	lastSystem string
	// lastLoggedMsgID 是最近一次成功落盘的 round_messages 已覆盖的最大时间线消息编号。
	lastLoggedMsgID int64
	// lastSummary 是最近一次成功落盘时写入 round_messages 的滚动摘要。
	lastSummary string
	// lastPendingView 是最近一次成功落盘时待办临时视图的指纹，不含时钟行。
	lastPendingView string
	// todoSeenMu 保护 todoSeen。
	todoSeenMu sync.Mutex
	// todoSeen 记录已经写过 todo_in 的待办 ID，避免重复入队事件。
	todoSeen map[string]struct{}
	// wakeCh 是容量为 1 的唤醒通道，由后台事件源与领域后台协程在持久化入队后非阻塞发信号。
	wakeCh chan struct{}
	// urgentMu 保护前台工具执行期间的突发思考通知通道 urgentCh；持锁期间不得调用外部回调或获取其他锁。
	urgentMu sync.Mutex
	// urgentCh 仅在前台工具执行期间非空，新事件入队后取出置空并关闭以触发突发思考，不消费 wakeCh。
	urgentCh chan struct{}
}

// loop 驱动同步常驻主循环直至 ctx 取消。
//
// 唤醒顺序固定为 drainWake -> loadPending -> 为空时 waitWake；
// 后台事件源必须先写持久化待办队列再发 wakeCh 信号，因此检查与睡眠之间不会丢失唤醒。
func (r *runner) loop(ctx context.Context) {
	var failCount int
	var compactedIdle bool
	var prevWoken map[string]struct{}
	for ctx.Err() == nil {
		r.drainWake()
		pending, err := r.loadPending(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failCount++
			r.logger.Error("botcore: list pending todos failed", "bot_id", r.cfg.botID, "err", err)
			waitBackoff(ctx, r.backoffDuration(failCount))
			continue
		}
		if len(pending) == 0 {
			failCount = 0
			prevWoken = nil
			if !compactedIdle {
				for _, summary := range r.timeline.Compact(ctx, r.model) {
					r.emitCompact(summary)
				}
				compactedIdle = true
			}
			r.waitWake(ctx)
			continue
		}
		compactedIdle = false
		reminded := unhandledTodoIDs(pending, prevWoken)
		if err := r.runStep(ctx, pending, reminded); err != nil {
			if ctx.Err() != nil {
				return
			}
			failCount++
			r.logger.Error("botcore: step failed (pending todos retained)", "bot_id", r.cfg.botID, "err", err)
			waitBackoff(ctx, r.backoffDuration(failCount))
			continue
		}
		prevWoken = wokenTodoIDs(pending)
		failCount = 0
	}
}

// loadPending 读取当前 pending 待办，并把尚未记录过的条目写成 todo_in。
func (r *runner) loadPending(ctx context.Context) ([]storecontract.TodoItem, error) {
	pending, err := r.todo.ListPending(ctx)
	if err != nil {
		return nil, err
	}
	r.notePendingTodos(pending)
	return pending, nil
}

// signalWake 向容量为 1 的唤醒通道非阻塞投递信号；若当前有前台工具在执行，
// 同时关闭突发思考广播通道触发转后台或取消，不消费 wakeCh。
func (r *runner) signalWake() {
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
	r.urgentMu.Lock()
	ch := r.urgentCh
	r.urgentCh = nil
	r.urgentMu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// drainWake 排空唤醒通道中已有的旧信号，供主循环重新扫描持久化队列前调用。
func (r *runner) drainWake() {
	select {
	case <-r.wakeCh:
	default:
	}
}

// waitWake 在队列为空时阻塞等待新待办唤醒或进程退出，不忙轮询。
func (r *runner) waitWake(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-r.wakeCh:
	}
}

// backoffDuration 按连续失败次数计算简单的有界指数退避时长。
func (r *runner) backoffDuration(failCount int) time.Duration {
	shift := failCount - 1
	if shift < 0 {
		shift = 0
	}
	if shift > maxBackoffShift {
		shift = maxBackoffShift
	}
	return r.cfg.retryBackoff * (1 << shift)
}

// waitBackoff 阻塞等待退避时长或响应 ctx 取消。
func waitBackoff(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
