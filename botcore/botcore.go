package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/botcore/internal/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/state"
)

// Instance 是单个自包含的单一主体 Bot 微内核运行时。
type Instance struct {
	cfg     Config
	logger  *slog.Logger
	state   core.StateStore
	hub     *mcpclient.Hub
	engine  *core.Engine
	mu      sync.Mutex
	started bool
	closed  bool
}

// New 使用内置状态库、MCP Hub 与单一主体 Engine 构造 botcore 实例。
func New(cfg Config, opts ...Option) (*Instance, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	logger := o.logger
	if logger == nil {
		logger = slog.Default()
	}

	store, err := state.Open(cfg.BotID, cfg.DataDir)
	if err != nil {
		return nil, err
	}

	model, err := newLLMModel(cfg.LLM)
	if err != nil {
		_ = store.Close()
		return nil, err
	}

	triage, err := resolveTriage(o.triage, cfg.TriageLLM)
	if err != nil {
		_ = store.Close()
		return nil, err
	}

	hub := mcpclient.NewHub(toMCPEndpoints(o.endpoints), mcpclient.HubOptions{
		State:        store,
		PollInterval: cfg.PollInterval,
		PollWaitSec:  cfg.PollWaitSec,
		Logger:       logger,
	})

	engine := core.NewEngine(core.EngineDeps{
		Config: engineConfigFrom(cfg),
		Model:  model,
		State:  store,
		Hub:    hub,
		Triage: triage,
		Logger: logger,
	})

	return &Instance{
		cfg:    cfg,
		logger: logger,
		state:  store,
		hub:    hub,
		engine: engine,
	}, nil
}

// newLLMModel 把公开 LLMConfig 转成内部模型配置，供主模型与分流模型共用同一构造路径。
func newLLMModel(cfg LLMConfig) (core.Model, error) {
	return llm.NewModel(llm.Config{
		Provider:     cfg.Provider,
		Model:        cfg.Model,
		BaseURL:      cfg.BaseURL,
		WireMode:     cfg.WireMode,
		MaxTokens:    cfg.MaxTokens,
		AuthInjector: cfg.AuthInjector,
		HTTPClient:   cfg.HTTPClient,
	})
}

// resolveTriage 优先使用调用方注入的分流器；否则在配置了 TriageLLM 时构造模型分流器。
func resolveTriage(override EventTriage, triageLLM *LLMConfig) (EventTriage, error) {
	if override != nil || triageLLM == nil {
		return override, nil
	}
	triageModel, err := newLLMModel(*triageLLM)
	if err != nil {
		return nil, fmt.Errorf("botcore: init triage llm: %w", err)
	}
	return core.NewModelTriage(triageModel), nil
}

// toMCPEndpoints 把公开端点配置转换成 MCP Hub 可连接的内部配置。
func toMCPEndpoints(endpoints []EndpointConfig) []mcpclient.EndpointConfig {
	epConfigs := make([]mcpclient.EndpointConfig, 0, len(endpoints))
	for _, ep := range endpoints {
		epConfigs = append(epConfigs, mcpclient.EndpointConfig{
			ID:           ep.ID,
			Kind:         ep.Kind,
			URL:          ep.URL,
			Command:      ep.Command,
			Args:         ep.Args,
			HTTPClient:   ep.HTTPClient,
			AuthInjector: ep.AuthInjector,
			Embedded:     ep.Embedded,
		})
	}
	return epConfigs
}

// engineConfigFrom 把根包 Config 映射为 core.EngineConfig，避免宿主直接依赖内部引擎配置。
func engineConfigFrom(cfg Config) core.EngineConfig {
	return core.EngineConfig{
		BotID:              cfg.BotID,
		SystemPrompt:       cfg.SystemPrompt,
		MaxSteps:           cfg.MaxSteps,
		MaxTokens:          cfg.MaxTokens,
		TimelineLimit:      cfg.TimelineLimit,
		CompactThreshold:   cfg.CompactThreshold,
		TurnTimeout:        cfg.TurnTimeout,
		MaxToolOutputBytes: cfg.MaxToolOutputBytes,
		MaxInboxAttempts:   cfg.MaxInboxAttempts,
		MaxSleepRejects:    cfg.MaxSleepRejects,
		InterruptGrace:     cfg.InterruptGrace,
		PassiveMaxBatch:    cfg.PassiveMaxBatch,
		PassiveMaxWait:     cfg.PassiveMaxWait,
		DisableSelfMount:   cfg.DisableSelfMount,
		DefaultHooks:       cfg.DefaultHooks,
		DefaultRoutines:    cfg.DefaultRoutines,
	}
}

// Start 初始化 MCP 连接并启动后台事件监视，调用后立即返回。
func (i *Instance) Start(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return ErrClosed
	}
	if i.started {
		return nil
	}
	if err := i.hub.Start(ctx); err != nil {
		return err
	}
	i.started = true
	return nil
}

// Run 启动 MCP 端点，并运行 Actor 事件/工作双循环，直到 ctx 被取消。
func (i *Instance) Run(ctx context.Context) error {
	if err := i.Start(ctx); err != nil {
		return err
	}
	return i.engine.Run(ctx)
}

// HandleEvent 为 ev 执行一次同步唤醒周期。
func (i *Instance) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	i.mu.Lock()
	closed := i.closed
	i.mu.Unlock()
	if closed {
		return ErrClosed
	}
	return i.engine.HandleEvent(ctx, ev)
}

// ListTools 返回全部对外工具（MCP 工具、内核元工具与 Routine）。
func (i *Instance) ListTools() []ToolSpec {
	return i.engine.ListTools()
}

// ListHooks 返回指定槽位的持久化生命周期 Hook；slot 为空时返回全部。
func (i *Instance) ListHooks(ctx context.Context, slot HookSlot) ([]HookSpec, error) {
	return i.engine.ListHooks(ctx, slot)
}

// DeleteHook 按 ID 删除持久化生命周期 Hook。
func (i *Instance) DeleteHook(ctx context.Context, id string) error {
	return i.engine.DeleteHook(ctx, id)
}

// ListSavedHooks 离线打开 Bot 轻状态包并列出持久化生命周期 Hook。
func ListSavedHooks(ctx context.Context, botID, dataDir string) ([]HookSpec, error) {
	store, err := state.Open(botID, dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = store.Close() }()
	return store.ListHooks(ctx, "")
}

// DeleteSavedHook 离线打开 Bot 轻状态包并按 ID 删除 Hook。
func DeleteSavedHook(ctx context.Context, botID, dataDir, hookID string) error {
	store, err := state.Open(botID, dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return store.DeleteHook(ctx, hookID)
}

// Close 关闭 MCP 会话以及本实例持有的状态存储。
func (i *Instance) Close() error {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return nil
	}
	i.closed = true
	i.mu.Unlock()

	var firstErr error
	if err := i.hub.Close(); err != nil {
		firstErr = fmt.Errorf("botcore: close hub: %w", err)
	}
	if i.state != nil {
		if err := i.state.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("botcore: close state: %w", err)
		}
	}
	return firstErr
}
