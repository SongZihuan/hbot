package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"github.com/SongZihuan/hbot/botcore/internal/eventlog"
	"github.com/SongZihuan/hbot/botcore/internal/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/internal/mcp"
	"github.com/SongZihuan/hbot/botcore/internal/store"
)

// Instance 是单个自包含的单一主体 Bot 微内核运行时。
//
// 由 [New] 直接装配核心域 [engine.Engine] 与 3 个外部适配器（store、llm、mcp），
// 对外仅保留生命周期方法 [Instance.Start]、[Instance.Run] 与 [Instance.Close]；
// 所有外部事件统一经 MCP 通道（[WithEndpoint] / [WithEmbeddedMCP]）流入。
type Instance struct {
	// cfg 是经 [Config.Validate] 校验并填充默认值后的实例配置。
	cfg Config
	// logger 是实例共用的结构化日志器。
	logger *slog.Logger
	// store 是本实例持有的轻状态包持久化存储。
	store *store.Store
	// events 是结构化运行事件日志；关闭或打开失败时为 nil，不影响主流程。
	events *eventlog.Logger
	// hub 管理全部外部及嵌入式 MCP 端点会话与事件采集。
	hub *mcpclient.Hub
	// eng 是负责同步常驻主循环、统一待办队列、时间线与记忆的核心引擎实体。
	eng *engine.Engine

	// mu 保护 started 与 closed 的生命周期状态转换。
	mu sync.Mutex
	// started 标记 MCP Hub 是否已完成启动。
	started bool
	// closed 标记实例是否已关闭，避免重复释放资源。
	closed bool
}

// New 装配 store、llm、mcp 与 engine 并返回 [Instance]。
//
// 参数：
//   - cfg：必填装配配置，会先经 [Config.Validate] 填充默认值。
//   - opts：可选装配项，例如 [WithEndpoint]、[WithEmbeddedMCP]、[WithMemoryStore]、[WithTodoStore]、[WithLogger]。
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

	st, err := store.Open(cfg.BotID, cfg.DataDir)
	if err != nil {
		return nil, err
	}
	events := openEventLog(cfg, logger)
	baseModel, err := llm.NewModel(llm.Config{
		Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, BaseURL: cfg.LLM.BaseURL,
		WireMode: cfg.LLM.WireMode, MaxTokens: cfg.LLM.MaxTokens,
		AuthInjector: cfg.LLM.AuthInjector, HTTPClient: cfg.LLM.HTTPClient,
	})
	if err != nil {
		_ = st.Close()
		_ = closeEventLog(events)
		return nil, err
	}
	sink := engineEvents{lg: events}
	model := llm.WithGuard(baseModel, llm.GuardConfig{
		MaxCallsPerWindow: cfg.MaxSteps, MaxTokensPerWindow: cfg.MaxTokens, Window: time.Minute,
		Events: sink,
	})
	memStore := o.memoryStore
	if memStore == nil {
		memStore = st
	}
	todoStore := o.todoStore
	var jobStore engine.JobStore = st
	var cronStore engine.CronStore = st
	if todoStore == nil {
		todoStore = st
	} else {
		// 自定义待办存储不一定会推进 SQLite 中的事件游标，而 MCP 事件源从 SQLite 恢复游标；
		// 这里在入队成功后同步推进 SQLite 游标，避免重启后重放旧事件。
		todoStore = todoStoreWithCursor{TodoStore: todoStore, cursors: st}
		jobStore = jobStoreWithTodo{JobStore: st, todo: todoStore}
		cronStore = cronStoreWithTodo{CronStore: st, todo: todoStore}
	}

	hub := mcpclient.NewHub(toMCPEndpoints(o.endpoints), mcpclient.HubOptions{
		Cursors: st, PollInterval: cfg.PollInterval, PollWaitSec: cfg.PollWaitSec, Logger: logger,
	})
	eng, err := engine.New(engine.Deps{
		Config: engine.Config{
			BotID: cfg.BotID, SystemPrompt: cfg.SystemPrompt, ActionTimeout: cfg.ActionTimeout,
			MaxBackgroundJobs: cfg.MaxBackgroundJobs, DefaultToolTimeout: cfg.DefaultToolTimeout,
			TimelineLimit: cfg.TimelineLimit, CompactThreshold: cfg.CompactThreshold,
			MaxToolOutputBytes: cfg.MaxToolOutputBytes,
		},
		Timeline: st,
		Todo:     todoStore,
		Jobs:     jobStore,
		Cron:     cronStore,
		Memory:   memStore,
		Sources:  map[string]engine.EventSource{"mcp": hub},
		Model:    model,
		Toolsets: map[string]engine.Toolset{"mcp": hub},
		Logger:   logger,
		Events:   sink,
	})
	if err != nil {
		_ = st.Close()
		_ = closeEventLog(events)
		return nil, err
	}
	return &Instance{cfg: cfg, logger: logger, store: st, events: events, hub: hub, eng: eng}, nil
}

// openEventLog 按配置打开事件日志；关闭或失败时返回 nil，只在普通日志里告警。
func openEventLog(cfg Config, logger *slog.Logger) *eventlog.Logger {
	if cfg.EventLogDisabled {
		return nil
	}
	lg, err := eventlog.Open(eventlog.Options{
		BotID:      cfg.BotID,
		DataDir:    cfg.DataDir,
		RetainDays: cfg.EventLogRetainDays,
		Secrets:    cfg.EventLogSecrets,
		Warn:       logger,
	})
	if err != nil {
		logger.Warn("botcore: event log unavailable", "bot_id", cfg.BotID, "err", err)
		return nil
	}
	return lg
}

// engineEvents 把 [eventlog.Logger] 适配为 [engine.EventSink]。
type engineEvents struct {
	// lg 是底层事件日志；为空时 Emit 直接返回。
	lg *eventlog.Logger
}

// Emit 把引擎事件转交给事件日志；日志为空时忽略。
func (s engineEvents) Emit(event string, attrs ...slog.Attr) {
	if s.lg == nil {
		return
	}
	s.lg.Emit(event, attrs...)
}

// closeEventLog 关闭事件日志；lg 为空时直接返回。
func closeEventLog(lg *eventlog.Logger) error {
	if lg == nil {
		return nil
	}
	return lg.Close()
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

// Close 关闭 MCP 会话、状态存储与事件日志。
//
// 重复调用是安全的；若多项关闭失败，返回第一个错误。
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
			firstErr = fmt.Errorf("botcore: close store: %w", err)
		}
	}
	if err := closeEventLog(i.events); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("botcore: close event log: %w", err)
	}
	return firstErr
}
