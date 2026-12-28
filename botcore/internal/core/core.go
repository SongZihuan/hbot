package core

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// EngineConfig 配置单一主体核心引擎 [Engine]。
type EngineConfig struct {
	// BotID 标识当前 Bot，写入日志与提示词变量；无默认值，由宿主传入。
	BotID string
	// SystemPrompt 是用户侧系统提示，会拼在内核协议提示之后；空字符串表示只用内核协议。
	SystemPrompt string
	// MaxSteps 限制单次唤醒周期的推理步数；<=0 时默认为 32。
	MaxSteps int
	// MaxTokens 限制单次唤醒周期累计 Token；<=0 表示不限制。
	MaxTokens int
	// TimelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认为 40。
	TimelineLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认为 50。
	CompactThreshold int
	// TurnTimeout 是单次唤醒周期的总超时；<=0 时默认为 5 分钟。
	TurnTimeout time.Duration
	// MaxToolOutputBytes 截断单次工具输出，避免撑爆上下文；<=0 时默认为 16384。
	MaxToolOutputBytes int
	// MaxInboxAttempts 是未读事件失败重试上限，达到后转为 dead；<=0 时默认为 3。
	MaxInboxAttempts int
	// MaxSleepRejects 是休眠门禁连续驳回上限；<=0 时默认为 2。
	MaxSleepRejects int
	// InterruptGrace 是 interrupt 到达后留给进行中工具的宽限期；<=0 时默认为 1500ms。
	InterruptGrace time.Duration
	// PassiveMaxBatch 是被动事件积压到该数量后强制唤醒；<=0 时默认为 20。
	PassiveMaxBatch int
	// PassiveMaxWait 是被动事件最长等待时间；<=0 时默认为 10 分钟。
	PassiveMaxWait time.Duration
	// DisableSelfMount 为 true 时禁止模型自行挂载 Hook 或定义 Routine。
	DisableSelfMount bool
	// DefaultHooks 是启动时仅在 ID 不存在时写入的默认 Hook。
	DefaultHooks []HookSpec
	// DefaultRoutines 是启动时仅在名称不存在时写入的默认 Routine。
	DefaultRoutines []RoutineSpec
}

// EngineDeps 汇总注入 [Engine] 的被驱动端口与配置。
//
// [EngineDeps.State] 为必填端口，其余端口可按运行模式省略。
type EngineDeps struct {
	// Config 是引擎运行参数。
	Config EngineConfig
	// Model 是主推理模型；唤醒周期依赖它生成回复。
	Model Model
	// State 是必填持久化端口。
	State StateStore
	// Hub 可选；为空时不启动事件采集，工具列表也不含 MCP 工具。
	Hub MCPHub
	// Triage 可选；为空时使用 DefaultTriage。
	Triage EventTriage
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Engine 是单一主体 Bot 运行时内核。
//
// 它只依赖抽象端口 [Model]、[StateStore]、[MCPHub]、[EventTriage]，
// 禁止导入同级 internal 实现包。主循环见 [Engine.Run]。
type Engine struct {
	cfg      EngineConfig
	model    Model
	state    StateStore
	hub      MCPHub
	triage   EventTriage
	hooks    *HookRunner
	routines *RoutineExecutor
	logger   *slog.Logger

	wakeCh chan struct{}

	// 由 mu 保护的 Actor 状态。
	mu              sync.Mutex
	busy            bool
	currentActivity string
	interruptCh     chan struct{} // 忙碌时每个唤醒周期都会替换
	queuedMidTurn   []InboxEvent
	passiveUnread   int
	passiveSince    time.Time
}

// NewEngine 根据注入端口构造单一主体核心引擎 [Engine]。
//
// [EngineDeps.State] 为必填端口；传入 nil 会立即 panic。
// 未设置的数值配置会写入默认值，并尝试写入 DefaultHooks / DefaultRoutines。
func NewEngine(deps EngineDeps) *Engine {
	if deps.State == nil {
		panic("core: StateStore is required")
	}
	cfg := deps.Config
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = 32
	}
	if cfg.TimelineLimit <= 0 {
		cfg.TimelineLimit = 40
	}
	if cfg.CompactThreshold <= 0 {
		cfg.CompactThreshold = 50
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 5 * time.Minute
	}
	if cfg.MaxToolOutputBytes <= 0 {
		cfg.MaxToolOutputBytes = 16384
	}
	if cfg.MaxInboxAttempts <= 0 {
		cfg.MaxInboxAttempts = 3
	}
	if cfg.MaxSleepRejects <= 0 {
		cfg.MaxSleepRejects = 2
	}
	if cfg.InterruptGrace <= 0 {
		cfg.InterruptGrace = 1500 * time.Millisecond
	}
	if cfg.PassiveMaxBatch <= 0 {
		cfg.PassiveMaxBatch = 20
	}
	if cfg.PassiveMaxWait <= 0 {
		cfg.PassiveMaxWait = 10 * time.Minute
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	triage := deps.Triage
	if triage == nil {
		triage = DefaultTriage{}
	}
	e := &Engine{
		cfg:      cfg,
		model:    deps.Model,
		state:    deps.State,
		hub:      deps.Hub,
		triage:   triage,
		hooks:    NewHookRunner(deps.State, logger),
		routines: NewRoutineExecutor(deps.State),
		logger:   logger,
		wakeCh:   make(chan struct{}, 1),
	}
	if err := e.hooks.Seed(context.Background(), cfg.DefaultHooks); err != nil {
		logger.Warn("core: seed default hooks failed", "err", err)
	}
	if err := e.routines.Seed(context.Background(), cfg.DefaultRoutines); err != nil {
		logger.Warn("core: seed default routines failed", "err", err)
	}
	return e
}

// Run 运行 Actor 双循环，直到 ctx 被取消。
//
// 并发事件入口把事件写入持久化 Inbox；单一主脑工作循环串行消费未读事件。
// 启动后首轮会立刻 [Engine.tryWakeBatch]，扫描重启前遗留的未读事件。
func (e *Engine) Run(ctx context.Context) error {
	var ingressWG sync.WaitGroup
	e.startIngressLoop(ctx, &ingressWG)
	defer ingressWG.Wait()

	// 主循环首轮会立刻 tryWakeBatch，扫描重启前遗留的未读事件，无需在循环前额外 signalWake。
	for {
		if ctx.Err() != nil {
			return nil
		}
		if e.tryWakeBatch(ctx, wakeNormal) {
			continue
		}
		if stop := e.waitForWake(ctx); stop {
			return nil
		}
	}
}

// startIngressLoop 在后台持续从 [MCPHub] 收事件并写入 Inbox，避免主循环被采集阻塞。
//
// Hub 为空时直接返回，不启动采集协程。
func (e *Engine) startIngressLoop(ctx context.Context, ingressWG *sync.WaitGroup) {
	if e.hub == nil {
		return
	}
	events := e.hub.Events()
	ingressWG.Add(1)
	go func() {
		defer ingressWG.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-events:
				if err := e.IngestEvent(ctx, ev); err != nil && ctx.Err() == nil {
					e.logger.Error("core: ingest event failed",
						"bot_id", e.cfg.BotID,
						"endpoint", ev.EndpointID,
						"event_id", ev.EventID,
						"err", err,
					)
				}
			}
		}
	}()
}

// wakeMode 决定主循环本轮如何消费未读 Inbox，避免用布尔开关做控制耦合。
type wakeMode string

const (
	// wakeNormal 表示常规唤醒：存在主动事件，或被动积压已达 PassiveMaxBatch 时取出批次。
	wakeNormal wakeMode = "normal"
	// wakePassiveTimeout 表示被动等待超时后，强制取出仅含被动事件的批次。
	wakePassiveTimeout wakeMode = "passive_timeout"
)

// tryWakeBatch 按 [wakeMode] 尝试取出一批未读事件并执行唤醒周期。
//
// 返回值：
//   - handled == true：本轮取出了非空批次并已尝试执行唤醒周期（失败会记日志并短暂退避）。
//   - handled == false：当前没有可立即处理的批次，主循环应进入等待。
func (e *Engine) tryWakeBatch(ctx context.Context, mode wakeMode) (handled bool) {
	batch, err := e.drainWakeBatch(ctx, mode)
	if err != nil && ctx.Err() == nil {
		e.logger.Error(mode.drainErr(), "err", err)
	}
	if len(batch) == 0 {
		return false
	}
	if err := e.runWakeCycle(ctx, batch); err != nil && ctx.Err() == nil {
		e.logger.Error(mode.cycleErr(), "bot_id", e.cfg.BotID, "err", err)
		sleepRetry(ctx, time.Second)
	}
	return true
}

// drainErr 返回该唤醒模式下列 Inbox 失败时的日志文案。
func (m wakeMode) drainErr() string {
	if m == wakePassiveTimeout {
		return "core: drain passive inbox failed"
	}
	return "core: drain inbox failed"
}

// cycleErr 返回该唤醒模式唤醒周期失败时的日志文案。
func (m wakeMode) cycleErr() string {
	if m == wakePassiveTimeout {
		return "core: passive wake cycle failed"
	}
	return "core: wake cycle failed"
}

// waitForWake 在没有可立即处理的批次时等待新事件、被动超时或取消。
//
// 返回值：
//   - stop == true：ctx 已取消，主循环应退出。
//   - stop == false：收到新事件或被动超时，主循环应继续扫描 Inbox。
func (e *Engine) waitForWake(ctx context.Context) (stop bool) {
	passiveTimer, passiveCh := e.passiveWaitTimer()
	select {
	case <-ctx.Done():
		if passiveTimer != nil {
			passiveTimer.Stop()
		}
		return true
	case <-e.wakeCh:
		if passiveTimer != nil {
			passiveTimer.Stop()
		}
		return false
	case <-passiveCh:
		e.tryWakeBatch(ctx, wakePassiveTimeout)
		return false
	}
}

// passiveWaitTimer 在存在被动积压时返回剩余等待定时器。
//
// 返回值：
//   - 有被动积压：返回定时器及其通道。
//   - 无被动积压：返回 nil, nil，调用方应忽略该等待分支。
func (e *Engine) passiveWaitTimer() (*time.Timer, <-chan time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.passiveUnread <= 0 || e.passiveSince.IsZero() {
		return nil, nil
	}
	rem := e.cfg.PassiveMaxWait - time.Since(e.passiveSince)
	if rem <= 0 {
		rem = time.Millisecond
	}
	timer := time.NewTimer(rem)
	return timer, timer.C
}

// ListHooks 返回持久化的生命周期 Hook；slot 为空时返回全部。
func (e *Engine) ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error) {
	return e.hooks.List(ctx, slot)
}

// DeleteHook 按 ID 删除生命周期 Hook。
func (e *Engine) DeleteHook(ctx context.Context, id string) error {
	return e.hooks.Delete(ctx, id)
}

// sleepRetry 在唤醒周期失败后短暂等待，避免错误时空转打满 CPU。
func sleepRetry(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
