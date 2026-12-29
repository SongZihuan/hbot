package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"github.com/SongZihuan/hbot/botcore/internal/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/star"
	"github.com/SongZihuan/hbot/botcore/internal/state"
)

// Instance 是单个自包含的单一主体 Bot 微内核运行时。
//
// 由 [New] 直接装配核心域 [engine.Engine] 与 4 个外部适配器（state、llm、mcp、star），
// 对外仅保留生命周期方法 [Instance.Start]、[Instance.Run] 与 [Instance.Close]；
// 所有外部事件统一经 MCP 通道（[WithEndpoint] / [WithEmbeddedMCP]）流入。
type Instance struct {
	// cfg 是经 [Config.Validate] 校验并填充默认值后的实例配置。
	cfg Config
	// logger 是实例共用的结构化日志器。
	logger *slog.Logger
	// store 是本实例持有的 SQLite 轻状态包存储。
	store *state.SQLiteStore
	// hub 管理全部外部及嵌入式 MCP 端点会话与事件采集。
	hub *mcpclient.Hub
	// eng 是负责 O/T/A 调度、收件箱与时间线的核心引擎实体。
	eng *engine.Engine

	// mu 保护 started 与 closed 的生命周期状态转换。
	mu sync.Mutex
	// started 标记 MCP Hub 是否已完成启动。
	started bool
	// closed 标记实例是否已关闭，避免重复释放资源。
	closed bool
}

// New 装配 state、llm、mcp、star 与 engine 并返回 [Instance]。
//
// 参数：
//   - cfg：必填装配配置，会先经 [Config.Validate] 填充默认值。
//   - opts：可选装配项，例如 [WithEndpoint]、[WithEmbeddedMCP]、[WithProgram]、[WithLogger]。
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
	baseModel, err := llm.NewModel(llm.Config{
		Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, BaseURL: cfg.LLM.BaseURL,
		WireMode: cfg.LLM.WireMode, MaxTokens: cfg.LLM.MaxTokens,
		AuthInjector: cfg.LLM.AuthInjector, HTTPClient: cfg.LLM.HTTPClient,
	})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	model := llm.WithGuard(baseModel, llm.GuardConfig{
		MaxCallsPerWindow: cfg.MaxSteps, MaxTokensPerWindow: cfg.MaxTokens, Window: time.Minute,
	})
	progSrc := o.program
	if progSrc == "" {
		progSrc = cfg.ProgramSource
	}
	starRT, err := star.New(progSrc, 0)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	starTools := star.NewToolset(starRT, star.ToolsetOptions{
		Store: store, DisableSelfWrite: cfg.DisableSelfMount, Logger: logger,
	})
	starTools.LoadSaved(context.Background())

	hub := mcpclient.NewHub(toMCPEndpoints(o.endpoints), mcpclient.HubOptions{
		Cursors: store, PollInterval: cfg.PollInterval, PollWaitSec: cfg.PollWaitSec, Logger: logger,
	})
	eng, err := engine.New(engine.Deps{
		Config: engine.Config{
			BotID: cfg.BotID, SystemPrompt: cfg.SystemPrompt, ActionTimeout: cfg.ActionTimeout,
			TimelineLimit: cfg.TimelineLimit, CompactThreshold: cfg.CompactThreshold,
			MaxToolOutputBytes: cfg.MaxToolOutputBytes, MaxInboxAttempts: cfg.MaxInboxAttempts,
		},
		Store:    store,
		Sources:  map[string]engine.EventSource{"mcp": hub},
		Models:   map[string]engine.Model{"default": model},
		Toolsets: map[string]engine.Toolset{"mcp": hub, "star": starTools},
		Program:  starRT,
		Logger:   logger,
	})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Instance{cfg: cfg, logger: logger, store: store, hub: hub, eng: eng}, nil
}

// toMCPEndpoints 把公开 [EndpointConfig] 转换为内部 MCP 端点配置。
func toMCPEndpoints(endpoints []EndpointConfig) []mcpclient.EndpointConfig {
	out := make([]mcpclient.EndpointConfig, 0, len(endpoints))
	for _, ep := range endpoints {
		out = append(out, mcpclient.EndpointConfig{
			ID: ep.ID, Kind: ep.Kind, URL: ep.URL, Command: ep.Command, Args: ep.Args,
			HTTPClient: ep.HTTPClient, AuthInjector: ep.AuthInjector, Embedded: ep.Embedded,
		})
	}
	return out
}

// Start 初始化 MCP 连接并启动后台事件监视，调用后立即返回。
//
// 已启动时再次调用会直接返回 nil；实例已关闭时返回 [ErrClosed]。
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

// Run 启动 MCP 端点并运行 [engine.Engine] 主循环，直到 ctx 被取消。
func (i *Instance) Run(ctx context.Context) error {
	if err := i.Start(ctx); err != nil {
		return err
	}
	return i.eng.Run(ctx)
}

// Close 关闭 MCP 会话与状态存储。
//
// 重复调用是安全的；若 Hub 与状态库都失败，返回第一个错误。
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
	if i.store != nil {
		if err := i.store.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("botcore: close state: %w", err)
		}
	}
	return firstErr
}
