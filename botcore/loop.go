package botcore

import (
	"context"
	"errors"
	"fmt"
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

// errAlreadyRunning 表示主循环正在运行中，禁止并发重复启动。
var errAlreadyRunning = errors.New("botcore: already running")

// runner 是同步常驻主循环运行时，在 [newRunner] 时完成装配，在 [runner.run] 期间驱动统一待办队列。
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
	// events 是可选的结构化运行事件槽。
	events llmcontract.EventSink
	// roundSeq 是本进程内递增的轮次序号。
	roundSeq uint64
	// roundID 保存当前轮次编号，供同轮事件串联。
	roundID atomic.Value
	// lastSystem 是最近一次已写入事件日志的系统提示词全文。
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
	// domainWakeCh 是容量为 1 的领域通知通道，供 cron 与 job 后台协程唤醒主循环。
	domainWakeCh chan struct{}
	// wakeCh 是容量为 1 的唤醒通道，由后台事件源与领域后台协程在持久化入队后非阻塞发信号。
	wakeCh chan struct{}
	// urgentMu 保护前台工具执行期间的突发思考通知通道 urgentCh；持锁期间不得调用外部回调或获取其他锁。
	urgentMu sync.Mutex
	// urgentCh 仅在前台工具执行期间非空，新事件入队后取出置空并关闭以触发突发思考，不消费 wakeCh。
	urgentCh chan struct{}
	// running 是原子运行门卫，防止同一 [runner] 被并发重复调用 [runner.run]。
	running atomic.Bool
}

// run 启动后台事件源并运行同步常驻主循环，直至 ctx 取消。
//
// 若主循环已在运行中，会立即返回 [errAlreadyRunning]；启动时加载待办失败也会直接返回错误。
func (r *runner) run(ctx context.Context) error {
	if !r.running.CompareAndSwap(false, true) {
		return errAlreadyRunning
	}
	defer r.running.Store(false)
	return r.runLoop(ctx)
}

// runLoop 恢复全部持久化待办、启动后台事件源，并驱动同步常驻主循环直至 ctx 取消。
//
// 唤醒顺序固定为 drainWake -> listPending -> 为空时 waitWake；
// 后台事件源必须先写持久化待办队列再发 wakeCh 信号，因此检查与睡眠之间不会丢失唤醒。
func (r *runner) runLoop(ctx context.Context) error {
	r.jobs.ResetForRun(ctx)
	defer r.jobs.Shutdown()
	if err := r.startupRecover(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	stopSources := r.startSources(ctx)
	defer stopSources()

	var failCount int
	var compactedIdle bool
	var prevWoken map[string]struct{}
	for ctx.Err() == nil {
		r.drainWake()
		pending, err := r.loadPending(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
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
				return nil
			}
			failCount++
			r.logger.Error("botcore: step failed (pending todos retained)", "bot_id", r.cfg.botID, "err", err)
			waitBackoff(ctx, r.backoffDuration(failCount))
			continue
		}
		prevWoken = wokenTodoIDs(pending)
		failCount = 0
	}
	return nil
}

// startupRecover 在主循环启动前恢复中断后台任务并预加载持久化待办队列。
func (r *runner) startupRecover(ctx context.Context) error {
	interrupted, err := r.jobs.RecoverInterrupted(ctx)
	for _, j := range interrupted {
		r.emitJob(j)
	}
	r.jobs.EndRecovery()
	if err != nil {
		return err
	}
	if _, err := r.todo.ListPending(ctx); err != nil {
		return fmt.Errorf("botcore: load pending todos: %w", err)
	}
	return nil
}

// startSources 启动全部已注册后台事件源、领域唤醒转发协程及定时调度协程，并返回取消并等待其退出的收尾函数。
func (r *runner) startSources(ctx context.Context) func() {
	srcCtx, cancelSources := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-srcCtx.Done():
				return
			case <-r.domainWakeCh:
				r.signalWake()
			}
		}
	}()
	go func() {
		defer wg.Done()
		r.cron.Run(srcCtx)
	}()
	for id, src := range r.sources {
		if src == nil {
			continue
		}
		wg.Add(1)
		go func(sourceID string, source mcpcontract.EventSource) {
			defer wg.Done()
			if err := source.Run(srcCtx, r.observationSink()); err != nil && srcCtx.Err() == nil {
				r.logger.Warn("botcore: event source exited with error", "source", sourceID, "err", err)
			}
		}(id, src)
	}
	return func() {
		cancelSources()
		wg.Wait()
	}
}

// runStep 同步执行一次思考，持久化助手消息后按序串行执行工具并落盘结果。
//
// 参数：
//   - pending：本轮从存储读取的活跃待办列表。
//   - reminded：上一轮已唤醒但仍未处理、本轮需附带明确提醒的待办 ID 集合。
//
// 时间线持久化失败时立即返回，不执行对应工具，也不追加无法配对的工具结果。
func (r *runner) runStep(ctx context.Context, pending []storecontract.TodoItem, reminded map[string]struct{}) error {
	req, err := r.buildThinkRequest(ctx, pending, reminded)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.RoundID = r.beginRound()
	r.emitSystemPrompt(req.System)
	r.emitRoundMessages(req.Messages)
	started := time.Now()
	resp, err := r.model.Generate(ctx, req)
	if err != nil {
		return fmt.Errorf("model generate: %w", err)
	}
	if resp == nil {
		return nil
	}
	r.emitThink(resp, started)
	assistantMsg := llmMessageToStore(llmcontract.Message{
		Role:      llmcontract.RoleAssistant,
		Content:   resp.Content,
		ToolCalls: resp.ToolCalls,
		CreatedAt: time.Now().UTC(),
	})
	if err := r.timeline.CommitThink(ctx, pending, assistantMsg); err != nil {
		return fmt.Errorf("commit think: %w", err)
	}
	r.commitRoundMessages(req.Messages)
	if len(resp.ToolCalls) == 0 {
		return nil
	}
	return r.runToolCalls(ctx, resp.ToolCalls)
}

// runToolCalls 在同一助手步内串行执行工具调用；一旦收到新事件触发突发思考，
// 剩余未执行调用全部写入配对的未执行结果后立即返回思考。
func (r *runner) runToolCalls(ctx context.Context, calls []llmcontract.ToolCall) error {
	urgentCh, stopUrgent := r.beginForegroundTools()
	defer stopUrgent()

	urgentTriggered := false
	var skippedIDs []string
	for _, tc := range calls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var res llmcontract.ToolResult
		r.emitToolCall(tc)
		toolStarted := time.Now()
		skipped := urgentTriggered || job.HasUrgentSignal(urgentCh)
		if skipped {
			urgentTriggered = true
			skippedIDs = append(skippedIDs, tc.ID)
			res = job.SkippedToolResult(tc)
		} else {
			r.emitToolStart(tc)
			out := r.executeTool(ctx, tc, urgentCh)
			res = out.Result
			if out.Urgent {
				urgentTriggered = true
			}
			r.emitToolDone(tc, res, toolStarted)
		}
		if skipped {
			r.emitToolResult(tc, res)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		toolMsg := llmMessageToStore(llmcontract.Message{
			Role:       llmcontract.RoleTool,
			ToolResult: &res,
			CreatedAt:  time.Now().UTC(),
		})
		if err := r.timeline.AppendToolResult(ctx, toolMsg); err != nil {
			return fmt.Errorf("append tool result (%s): %w", tc.Name, err)
		}
	}
	if urgentTriggered {
		r.emitUrgent(skippedIDs)
	}
	return nil
}

// beginForegroundTools 登记前台工具执行阶段，返回突发思考广播通道与收尾注销函数。
func (r *runner) beginForegroundTools() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	r.urgentMu.Lock()
	r.urgentCh = ch
	r.urgentMu.Unlock()
	return ch, func() {
		r.urgentMu.Lock()
		if r.urgentCh == ch {
			r.urgentCh = nil
		}
		r.urgentMu.Unlock()
	}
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
