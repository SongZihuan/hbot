package botcore

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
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
	baseModel, err := llm.NewModel(llm.Config{
		Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, BaseURL: cfg.LLM.BaseURL,
		WireMode: cfg.LLM.WireMode, MaxTokens: cfg.LLM.MaxTokens,
		AuthInjector: cfg.LLM.AuthInjector, HTTPClient: cfg.LLM.HTTPClient,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	model := llm.WithGuard(baseModel, llm.GuardConfig{
		MaxCallsPerWindow: cfg.MaxSteps, MaxTokensPerWindow: cfg.MaxTokens, Window: time.Minute,
	})
	memStore := o.memoryStore
	if memStore == nil {
		memStore = st
	}
	todoStore := o.todoStore
	var jobStore engine.JobStore = st
	if todoStore == nil {
		todoStore = st
	} else {
		// 自定义待办存储不一定会推进 SQLite 中的事件游标，而 MCP 事件源从 SQLite 恢复游标；
		// 这里在入队成功后同步推进 SQLite 游标，避免重启后重放旧事件。
		todoStore = todoStoreWithCursor{TodoStore: todoStore, cursors: st}
		jobStore = jobStoreWithTodo{JobStore: st, todo: todoStore}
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
		Memory:   memStore,
		Sources:  map[string]engine.EventSource{"mcp": hub},
		Model:    model,
		Toolsets: map[string]engine.Toolset{"mcp": hub},
		Logger:   logger,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	return &Instance{cfg: cfg, logger: logger, store: st, hub: hub, eng: eng}, nil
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
			firstErr = fmt.Errorf("botcore: close store: %w", err)
		}
	}
	return firstErr
}

// todoStoreWithCursor 包装自定义统一待办队列存储，在外部观察入队成功后推进默认 SQLite 存储中的事件游标。
type todoStoreWithCursor struct {
	engine.TodoStore
	// cursors 是保存事件游标的默认 SQLite 存储。
	cursors *store.Store
}

// EnqueueObservation 先写入自定义待办存储，成功后再推进 SQLite 事件游标。
//
// 游标推进失败只影响重启后的重放位置，事件本身已入队，因此不作为入队失败返回。
func (s todoStoreWithCursor) EnqueueObservation(ctx context.Context, obs engine.Observation) (engine.TodoItem, bool, error) {
	item, newly, err := s.TodoStore.EnqueueObservation(ctx, obs)
	if err != nil {
		return item, newly, err
	}
	if obs.Cursor != "" && obs.EventName != "" {
		_ = s.cursors.SaveEventCursor(ctx, engine.CursorRecord{
			EndpointID: obs.EndpointID,
			EventName:  obs.EventName,
			Cursor:     obs.Cursor,
			UpdatedAt:  obs.Timestamp,
		})
	}
	return item, newly, nil
}

// jobStoreWithTodo 在使用自定义 [TodoStore] 时，把 SQLite 持久化后的后台任务事件同步转发到自定义待办存储。
type jobStoreWithTodo struct {
	engine.JobStore
	// todo 是自定义待办存储端口。
	todo engine.TodoStore
}

// jobNoticeForwarder 是 SQLite 存储提供的通知转发进度记录能力。
type jobNoticeForwarder interface {
	ListUnforwardedJobNotices(ctx context.Context) ([]engine.Job, error)
	MarkJobNoticeForwarded(ctx context.Context, id string) error
}

// forwardJobNotice 把一条后台任务通知幂等写入自定义待办存储，成功后在 SQLite 中标记已转发。
func (s jobStoreWithTodo) forwardJobNotice(ctx context.Context, job engine.Job, notice engine.JobTodoNotice) (bool, error) {
	_, newly, err := s.todo.EnqueueObservation(ctx, engine.Observation{
		EndpointID: "job",
		EventID:    job.ID,
		EventName:  notice.EventName,
		Text:       notice.Title,
		RawData:    notice.Detail,
		Timestamp:  job.FinishedAt,
	})
	if err != nil {
		return false, err
	}
	// 通知已写入自定义待办存储；标记失败不影响本次投递结果，最多导致下次启动再幂等补投一次。
	if fw, ok := s.JobStore.(jobNoticeForwarder); ok {
		_ = fw.MarkJobNoticeForwarded(ctx, job.ID)
	}
	return newly, nil
}

// CompleteJob 在 SQLite 原子更新完成后，若存在新待办通知则同步写入自定义待办存储。
func (s jobStoreWithTodo) CompleteJob(ctx context.Context, in engine.JobCompleteInput) (engine.Job, bool, error) {
	job, newly, err := s.JobStore.CompleteJob(ctx, in)
	if err != nil || !newly || in.Todo == nil {
		return job, newly, err
	}
	forwarded, enqErr := s.forwardJobNotice(ctx, job, *in.Todo)
	if enqErr != nil {
		return job, newly, enqErr
	}
	return job, forwarded, nil
}

// InterruptRunningJobs 在 SQLite 原子标记中断后，把中断事件幂等转发到自定义待办存储。
func (s jobStoreWithTodo) InterruptRunningJobs(ctx context.Context, now time.Time) ([]engine.Job, int, error) {
	jobs, newly, err := s.JobStore.InterruptRunningJobs(ctx, now)
	if err != nil {
		return jobs, newly, err
	}
	for _, job := range jobs {
		if _, enqErr := s.forwardJobNotice(ctx, job, jobNotice(job)); enqErr != nil {
			return jobs, newly, enqErr
		}
	}
	return jobs, newly, nil
}

// SyncJobNotices 在启动时把尚未成功转发到自定义待办存储的终态通知补投一次。
//
// 只补投 SQLite 中标记为未转发的任务，已转发过的通知即使后来被自定义存储办结或删除，也不会再次写入。
func (s jobStoreWithTodo) SyncJobNotices(ctx context.Context) (int, error) {
	fw, ok := s.JobStore.(jobNoticeForwarder)
	if !ok {
		return 0, nil
	}
	jobs, err := fw.ListUnforwardedJobNotices(ctx)
	if err != nil {
		return 0, err
	}
	newlyCount := 0
	for _, job := range jobs {
		newly, enqErr := s.forwardJobNotice(ctx, job, jobNotice(job))
		if enqErr != nil {
			return newlyCount, enqErr
		}
		if newly {
			newlyCount++
		}
	}
	return newlyCount, nil
}

// jobNotice 生成后台任务终态通知的待办内容。
func jobNotice(job engine.Job) engine.JobTodoNotice {
	raw, _ := json.Marshal(map[string]any{
		"job_id":    job.ID,
		"tool_name": job.ToolName,
		"status":    job.Status,
		"is_error":  job.IsError,
		"result":    job.Result,
	})
	return engine.JobTodoNotice{
		EventName: "job." + string(job.Status),
		Title:     fmt.Sprintf("background job %s %s (%s)", job.ID, job.Status, job.ToolName),
		Detail:    raw,
	}
}
