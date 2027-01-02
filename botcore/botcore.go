package botcore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	"github.com/SongZihuan/hbot/botcore/llm"
	mcpclient "github.com/SongZihuan/hbot/botcore/mcp"
	"github.com/SongZihuan/hbot/botcore/runlog"
	"github.com/SongZihuan/hbot/botcore/store"
)

// Instance 是单个自包含的单一主体 Bot 微内核运行时。
//
// 由 [New] 完成纯内存校验与参数保存（无副作用），对外仅保留 [Instance.Serve] 与 [Instance.Ready]；
// 所有外部事件统一经 MCP 通道（[WithEndpoint] / [WithEmbeddedMCP]）流入。
type Instance struct {
	// cfg 是经 [Config.Validate] 校验并填充默认值后的实例配置。
	cfg Config
	// logger 是实例共用的结构化日志器。
	logger *slog.Logger
	// endpoints 是待在 [Instance.Serve] 阶段连接的外部或嵌入式 MCP 端点配置副本。
	endpoints []EndpointConfig
	// model 是由 [New] 纯内存构造并校验的基础模型适配器。
	model llmcontract.Model

	// mu 保护 served 状态转换，确保单实例只能调用一次 [Instance.Serve]。
	mu sync.Mutex
	// served 标记 [Instance.Serve] 是否已被调用。
	served bool
	// ready 在 [Instance.Serve] 完成全部启动步骤后关闭。
	ready chan struct{}
}

// assembledRuntime 汇总 [Instance.Serve] 启动阶段打开的资源与内部运行时。
type assembledRuntime struct {
	// store 是本实例持有的轻状态包持久化存储。
	store *store.Store
	// runLog 是结构化运行日志；关闭或打开失败时为 nil。
	runLog *runlog.Logger
	// hub 管理全部外部及嵌入式 MCP 端点会话与事件采集。
	hub *mcpclient.Hub
	// eng 是负责同步常驻主循环与跨领域协调的内部运行时。
	eng *runner
}

// New 校验配置与 LLM 参数并返回无副作用的 [Instance]。
//
// 本函数不打开状态存储、不打开运行日志、不连接 MCP、不启动 goroutine；
// 全部运行资源均在 [Instance.Serve] 中打开并在返回前释放。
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

	baseModel, err := llm.NewModel(llm.Config{
		Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, BaseURL: cfg.LLM.BaseURL,
		WireMode: cfg.LLM.WireMode, MaxTokens: cfg.LLM.MaxTokens,
		AuthInjector: cfg.LLM.AuthInjector, HTTPClient: cfg.LLM.HTTPClient,
	})
	if err != nil {
		return nil, wrapConfigError(err)
	}
	return &Instance{
		cfg:       cfg,
		logger:    logger,
		endpoints: slices.Clone(o.endpoints),
		model:     baseModel,
		ready:     make(chan struct{}),
	}, nil
}

// Ready 返回启动完成信号通道；启动全部成功并进入主循环前会关闭该通道。
func (i *Instance) Ready() <-chan struct{} {
	if i == nil {
		return nil
	}
	return i.ready
}

// Serve 阻塞完成启动（打开存储与运行日志、装配运行时、连接 MCP Hub、恢复中断后台任务、
// 预加载待办、启动定时与事件源）并运行主循环，直至 ctx 取消或出现不可恢复错误。
//
// 单个 [Instance] 只能调用一次 Serve。启动成功并准备进入主循环时关闭 [Instance.Ready] 通道。
// 无论启动失败、运行出错还是正常取消，返回前都会按顺序停止事件源与后台任务、
// 关闭 MCP Hub、状态存储与运行日志，并把全部关闭错误合并返回。
func (i *Instance) Serve(ctx context.Context) (retErr error) {
	if i == nil {
		return errors.New("botcore: instance is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	i.mu.Lock()
	if i.served {
		i.mu.Unlock()
		return errors.New("botcore: instance can only be served once")
	}
	i.served = true
	i.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	var (
		rt         assembledRuntime
		hubStarted bool
		stopRunner func()
	)
	defer func() {
		if stopRunner != nil {
			stopRunner()
		}
		var closeErrs []error
		if hubStarted && rt.hub != nil {
			if err := rt.hub.Close(); err != nil {
				closeErrs = append(closeErrs, fmt.Errorf("botcore: close hub: %w", err))
			}
		}
		if rt.store != nil {
			if err := rt.store.Close(); err != nil {
				closeErrs = append(closeErrs, fmt.Errorf("botcore: close store: %w", err))
			}
		}
		if err := closeRunLog(rt.runLog); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("botcore: close run log: %w", err))
		}
		if len(closeErrs) > 0 {
			retErr = errors.Join(retErr, errors.Join(closeErrs...))
		}
	}()

	var err error
	rt, err = i.assembleRuntime()
	if err != nil {
		return err
	}
	if err := rt.hub.Start(ctx); err != nil {
		return wrapConfigError(err)
	}
	hubStarted = true

	stopRunner, err = rt.eng.start(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	close(i.ready)
	rt.eng.loop(ctx)
	return nil
}

// assembleRuntime 在 [Instance.Serve] 启动阶段打开存储与运行日志，并装配 MCP Hub 与内部 [runner]。
//
// 若装配 [runner] 失败，会先释放已打开的存储与运行日志。
func (i *Instance) assembleRuntime() (assembledRuntime, error) {
	st, err := store.Open(i.cfg.BotID, i.cfg.DataDir)
	if err != nil {
		return assembledRuntime{}, wrapConfigError(err)
	}
	runLog := openRunLog(i.cfg, i.logger)
	sink := runLogSink{lg: runLog}
	model := llm.WithGuard(i.model, llm.GuardConfig{RunLog: sink})

	hub := mcpclient.NewHub(toMCPEndpoints(i.endpoints), mcpclient.HubOptions{
		Cursors: st, PollInterval: i.cfg.PollInterval, PollWaitSec: i.cfg.PollWaitSec, Logger: i.logger,
	})
	eng, err := newRunner(runnerDeps{
		cfg: runnerConfig{
			botID:              i.cfg.BotID,
			systemPrompt:       i.cfg.SystemPrompt,
			actionTimeout:      i.cfg.ActionTimeout,
			maxBackgroundJobs:  i.cfg.MaxBackgroundJobs,
			defaultToolTimeout: toLLMTimeoutPolicy(i.cfg.DefaultToolTimeout),
			timelineLimit:      i.cfg.TimelineLimit,
			compactThreshold:   i.cfg.CompactThreshold,
			maxToolOutputBytes: i.cfg.MaxToolOutputBytes,
		},
		timeline: st,
		todo:     st,
		jobs:     st,
		cron:     st,
		memory:   st,
		sources:  map[string]mcpcontract.EventSource{"mcp": hub},
		model:    model,
		toolsets: map[string]toolset{"mcp": adaptMCPToolset(hub)},
		logger:   i.logger,
		runLog:   sink,
	})
	if err != nil {
		_ = st.Close()
		_ = closeRunLog(runLog)
		return assembledRuntime{}, wrapConfigError(err)
	}
	return assembledRuntime{store: st, runLog: runLog, hub: hub, eng: eng}, nil
}

// openRunLog 按配置打开运行日志；关闭或失败时返回 nil，只在普通日志里告警。
func openRunLog(cfg Config, logger *slog.Logger) *runlog.Logger {
	if cfg.RunLogDisabled {
		return nil
	}
	lg, err := runlog.Open(runlog.Options{
		BotID:       cfg.BotID,
		DataDir:     cfg.DataDir,
		RetainDays:  cfg.RunLogRetainDays,
		Secrets:     cfg.RunLogSecrets,
		SecretsFunc: cfg.RunLogSecretsFunc,
		Warn:        logger,
	})
	if err != nil {
		logger.Warn("botcore: run log unavailable", "bot_id", cfg.BotID, "err", err)
		return nil
	}
	return lg
}

// closeRunLog 关闭运行日志；lg 为空时直接返回。
func closeRunLog(lg *runlog.Logger) error {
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
