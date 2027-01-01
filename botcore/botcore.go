package botcore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	"github.com/SongZihuan/hbot/botcore/eventlog"
	"github.com/SongZihuan/hbot/botcore/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/mcp"
	"github.com/SongZihuan/hbot/botcore/store"
)

// ErrClosed 表示实例已关闭。
var ErrClosed = errors.New("botcore: closed")

// Instance 是单个自包含的单一主体 Bot 微内核运行时。
//
// 由 [New] 装配各领域包与 3 个外部适配器（store、llm、mcp），
// 对外仅保留生命周期方法 [Instance.Start] 与 [Instance.Close]；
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
	// eng 是负责同步常驻主循环与跨领域协调的内部运行时。
	eng *runner

	// mu 保护 started、closed、cancel 与 done 的生命周期状态转换。
	mu sync.Mutex
	// started 标记实例是否已完成启动并拉起后台主循环。
	started bool
	// closed 标记实例是否已关闭，避免重复释放资源。
	closed bool
	// cancel 取消实例运行期上下文，停止主循环、定时调度与事件源。
	cancel context.CancelFunc
	// done 在后台主循环及其收尾工作全部退出后关闭，供 [Instance.Close] 等待。
	done chan struct{}
}

// New 装配 store、llm、mcp、各领域包与主循环运行时并返回 [Instance]。
//
// 参数：
//   - cfg：必填装配配置，会先经 [Config.Validate] 填充默认值。
//   - opts：可选装配项，例如 [WithEndpoint]、[WithEmbeddedMCP]、[WithLogger]。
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
		return nil, wrapConfigError(err)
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
		return nil, wrapConfigError(err)
	}
	sink := eventLogSink{lg: events}
	model := llm.WithGuard(baseModel, llm.GuardConfig{Events: sink})

	hub := mcpclient.NewHub(toMCPEndpoints(o.endpoints), mcpclient.HubOptions{
		Cursors: st, PollInterval: cfg.PollInterval, PollWaitSec: cfg.PollWaitSec, Logger: logger,
	})
	eng, err := newRunner(runnerDeps{
		cfg: runnerConfig{
			botID:              cfg.BotID,
			systemPrompt:       cfg.SystemPrompt,
			actionTimeout:      cfg.ActionTimeout,
			maxBackgroundJobs:  cfg.MaxBackgroundJobs,
			defaultToolTimeout: toLLMTimeoutPolicy(cfg.DefaultToolTimeout),
			timelineLimit:      cfg.TimelineLimit,
			compactThreshold:   cfg.CompactThreshold,
			maxToolOutputBytes: cfg.MaxToolOutputBytes,
		},
		timeline: st,
		todo:     st,
		jobs:     st,
		cron:     st,
		memory:   st,
		sources:  map[string]mcpcontract.EventSource{"mcp": hub},
		model:    model,
		toolsets: map[string]toolset{"mcp": adaptMCPToolset(hub)},
		logger:   logger,
		events:   sink,
	})
	if err != nil {
		_ = st.Close()
		_ = closeEventLog(events)
		return nil, wrapConfigError(err)
	}
	return &Instance{cfg: cfg, logger: logger, store: st, events: events, hub: hub, eng: eng}, nil
}

// Start 一次性完成全部启动工作（连接 MCP Hub、恢复中断后台任务、预加载待办、启动定时与事件源），
// 全部成功后在后台 goroutine 运行主循环并立即返回。
//
// 传入的 ctx 仅用于启动阶段；启动成功后实例运行的生命周期由内部上下文控制，直至调用 [Instance.Close]。
// 任何启动步骤失败都会回滚已启动部分并返回错误，且保持实例未关闭，调用方仍需调用 [Instance.Close] 释放存储与日志资源。
//
// 重复调用语义：
//   - 已启动且未关闭时再次调用直接返回 nil（幂等）。
//   - 实例已关闭时返回 [ErrClosed]。
func (i *Instance) Start(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return ErrClosed
	}
	if i.started {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := i.hub.Start(ctx); err != nil {
		return wrapConfigError(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	stopRunner, err := i.eng.start(ctx, runCtx)
	if err != nil {
		cancel()
		_ = i.hub.Close()
		return err
	}
	done := make(chan struct{})
	i.cancel = cancel
	i.done = done
	i.started = true
	go func() {
		defer close(done)
		defer stopRunner()
		i.eng.loop(runCtx)
	}()
	return nil
}

// Close 取消内部运行期上下文，停止主循环并等待其退出（含事件源与后台任务收尾），
// 再依次关闭 MCP Hub、状态存储与事件日志。
//
// 重复调用是安全的；若多项关闭失败，返回第一个错误。
func (i *Instance) Close() error {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return nil
	}
	i.closed = true
	cancel := i.cancel
	done := i.done
	i.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}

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

// openEventLog 按配置打开事件日志；关闭或失败时返回 nil，只在普通日志里告警。
func openEventLog(cfg Config, logger *slog.Logger) *eventlog.Logger {
	if cfg.EventLogDisabled {
		return nil
	}
	lg, err := eventlog.Open(eventlog.Options{
		BotID:       cfg.BotID,
		DataDir:     cfg.DataDir,
		RetainDays:  cfg.EventLogRetainDays,
		Secrets:     cfg.EventLogSecrets,
		SecretsFunc: cfg.EventLogSecretsFunc,
		Warn:        logger,
	})
	if err != nil {
		logger.Warn("botcore: event log unavailable", "bot_id", cfg.BotID, "err", err)
		return nil
	}
	return lg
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
			ID: ep.ID, Kind: mcpclient.EndpointKind(ep.Kind), URL: ep.URL, Command: ep.Command, Args: ep.Args,
			EnvFunc: ep.EnvFunc, HTTPClient: ep.HTTPClient, AuthInjector: ep.AuthInjector, Embedded: ep.Embedded,
		})
	}
	return out
}
