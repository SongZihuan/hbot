package core

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// EngineConfig 配置单一主体核心引擎 Engine。
type EngineConfig struct {
	BotID              string
	SystemPrompt       string
	MaxSteps           int
	MaxTokens          int
	TimelineLimit      int
	CompactThreshold   int
	TurnTimeout        time.Duration
	MaxToolOutputBytes int
	MaxInboxAttempts   int
	MaxSleepRejects    int
	InterruptGrace     time.Duration
	PassiveMaxBatch    int
	PassiveMaxWait     time.Duration
	DisableSelfMount   bool
	DefaultHooks       []HookSpec
	DefaultRoutines    []RoutineSpec
}

// EngineDeps 汇总注入 Engine 的被驱动端口与配置。
type EngineDeps struct {
	Config EngineConfig
	Model  Model
	Memory MemoryStore
	Hub    MCPHub
	Triage EventTriage
	Logger *slog.Logger
}

// Engine 是单一主体 Bot 运行时内核。
// 它只依赖抽象端口（Model、MemoryStore、MCPHub、EventTriage），
// 禁止导入同级 internal 实现包。
type Engine struct {
	cfg      EngineConfig
	model    Model
	memory   MemoryStore
	hub      MCPHub
	triage   EventTriage
	hooks    *HookRunner
	routines *RoutineExecutor
	logger   *slog.Logger

	wakeCh chan struct{}

	// Actor state guarded by mu.
	mu              sync.Mutex
	busy            bool
	currentActivity string
	interruptCh     chan struct{} // replaced per wake cycle when busy
	queuedMidTurn   []InboxEvent
	passiveUnread   int
	passiveSince    time.Time

	// In-memory fallback storage when MemoryStore is nil (unit tests / stateless mode).
	memNextID   int64
	memInbox    []InboxEvent
	memSeen     map[string]bool
	memTimeline []Message
	memSummary  *TimelineSummary
}

// NewEngine 根据注入端口构造单一主体核心引擎。
func NewEngine(deps EngineDeps) *Engine {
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
		memory:   deps.Memory,
		hub:      deps.Hub,
		triage:   triage,
		hooks:    NewHookRunner(deps.Memory, logger),
		routines: NewRoutineExecutor(deps.Memory),
		logger:   logger,
		wakeCh:   make(chan struct{}, 1),
		memSeen:  make(map[string]bool),
	}
	if err := e.hooks.Seed(context.Background(), cfg.DefaultHooks); err != nil {
		logger.Warn("core: seed default hooks failed", "err", err)
	}
	if err := e.routines.Seed(context.Background(), cfg.DefaultRoutines); err != nil {
		logger.Warn("core: seed default routines failed", "err", err)
	}
	return e
}

// Run 运行 Actor 双循环：并发事件入口把事件写入持久化 Inbox，
// 单一主脑工作循环串行消费未读事件，直到 ctx 被取消。
func (e *Engine) Run(ctx context.Context) error {
	var ingressWG sync.WaitGroup
	e.startIngressLoop(ctx, &ingressWG)
	defer ingressWG.Wait()

	// 崩溃恢复：启动后立刻检查重启前遗留的未读事件。
	e.signalWake()

	for {
		if ctx.Err() != nil {
			return nil
		}
		if e.tryWakeBatch(ctx, false, "core: drain inbox failed", "core: wake cycle failed") {
			continue
		}
		if stop := e.waitForWake(ctx); stop {
			return nil
		}
	}
}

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

func (e *Engine) tryWakeBatch(ctx context.Context, includePassiveOnly bool, drainErr, cycleErr string) bool {
	batch, err := e.drainWakeBatch(ctx, includePassiveOnly)
	if err != nil && ctx.Err() == nil {
		e.logger.Error(drainErr, "err", err)
	}
	if len(batch) == 0 {
		return false
	}
	if err := e.runWakeCycle(ctx, batch); err != nil && ctx.Err() == nil {
		e.logger.Error(cycleErr, "bot_id", e.cfg.BotID, "err", err)
		sleepRetry(ctx, time.Second)
	}
	return true
}

func (e *Engine) waitForWake(ctx context.Context) bool {
	passiveTimer, passiveCh := e.passiveWaitTimer()
	select {
	case <-ctx.Done():
		stopTimer(passiveTimer)
		return true
	case <-e.wakeCh:
		stopTimer(passiveTimer)
		return false
	case <-passiveCh:
		e.tryWakeBatch(ctx, true, "core: drain passive inbox failed", "core: passive wake cycle failed")
		return false
	}
}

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

func stopTimer(timer *time.Timer) {
	if timer != nil {
		timer.Stop()
	}
}

// ListHooks 返回持久化或内存中的生命周期 Hook。
func (e *Engine) ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error) {
	return e.hooks.List(ctx, slot)
}

// DeleteHook 按 ID 删除生命周期 Hook。
func (e *Engine) DeleteHook(ctx context.Context, id string) error {
	return e.hooks.Delete(ctx, id)
}

func sleepRetry(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
