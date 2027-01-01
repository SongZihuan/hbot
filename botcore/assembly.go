package botcore

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/eventlog"
	"github.com/SongZihuan/hbot/botcore/job"
	"github.com/SongZihuan/hbot/botcore/memory"
	"github.com/SongZihuan/hbot/botcore/timeline"
	"github.com/SongZihuan/hbot/botcore/todo"
)

const (
	// defaultMemoryToolsetKey 是内置记忆工具集的默认注册名。
	defaultMemoryToolsetKey = "memory"
	// defaultTodoToolsetKey 是内置待办工具集的默认注册名。
	defaultTodoToolsetKey = "todo"
	// defaultJobToolsetKey 是内置后台任务工具集的默认注册名。
	defaultJobToolsetKey = "job"
	// defaultCronToolsetKey 是内置定时唤醒工具集的默认注册名。
	defaultCronToolsetKey = "cron"
	// defaultMaxBackgroundJobs 是未配置 maxBackgroundJobs 时的默认并发后台任务上限。
	defaultMaxBackgroundJobs = 8
)

// toolset 是供主循环同步调用的统一工具集合接口，使用 common/llm 类型。
//
// 幂等约定：不允许转后台（后台超时为 0）且具有副作用的工具，实现方必须自行保证幂等（例如使用去重 ID）；
// 前台超时或突发思考触发取消时，主循环只发送取消信号、不等待协程退出，并在工具结果中标注「副作用不确定」。
type toolset interface {
	ListTools() []llmcontract.ToolSpec
	Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error)
}

// runnerConfig 配置内部 [runner] 的同步循环、工具超时、后台任务与时间线参数。
type runnerConfig struct {
	// botID 是当前 Bot 标识，用于日志关联。
	botID string
	// systemPrompt 是宿主侧角色系统提示。
	systemPrompt string
	// actionTimeout 是兼容默认前台超时（及内置工具前台上限）；<=0 时默认 2 分钟。
	actionTimeout time.Duration
	// maxBackgroundJobs 是允许同时运行的后台任务上限；0 时默认 8，负数报 [ErrInvalidConfig]。
	maxBackgroundJobs int
	// defaultToolTimeout 可选；覆盖未声明 [llmcontract.ToolSpec.Timeout] 的外部/MCP 工具默认策略。
	defaultToolTimeout *llmcontract.ToolTimeoutPolicy
	// retryBackoff 是思考或待办加载失败后的基础退避时长；<=0 时默认 1 秒。
	retryBackoff time.Duration
	// timelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认 40。
	timelineLimit int
	// compactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	compactThreshold int
	// maxToolOutputBytes 限制单次落盘工具输出字节数；<=0 时默认 16384。
	maxToolOutputBytes int
}

// runnerDeps 汇总构造内部 [runner] 所需的端口依赖。
type runnerDeps struct {
	// cfg 是核心运行参数。
	cfg runnerConfig
	// timeline 必填；时间线与滚动摘要持久化存储。
	timeline storecontract.TimelineStore
	// todo 必填；统一持久化待办队列存储。
	todo storecontract.TodoStore
	// jobs 可选；为空时优先复用实现 [storecontract.JobStore] 的 todo，否则回退内存实现。
	jobs storecontract.JobStore
	// cron 可选；为空时优先复用实现 [storecontract.CronStore] 的 todo，否则回退内存实现。
	cron storecontract.CronStore
	// memory 可选；非空时自动注入快照并注册 memory__* 工具集。
	memory storecontract.MemoryStore
	// sources 可选；按名称注册 0..N 个独立后台事件源。
	sources map[string]mcpcontract.EventSource
	// model 必填；推理模型端口。
	model llmcontract.Model
	// toolsets 可选；按名称注册 0..N 个外部工具集。
	toolsets map[string]toolset
	// logger 可选；为空时使用 slog.Default。
	logger *slog.Logger
	// events 可选；结构化运行事件槽，为空时不记录事件。
	events llmcontract.EventSink
}

// builtinToolsets 汇总主循环自动挂载的内置工具集。
type builtinToolsets struct {
	// fgTimeout 是统一补齐到未声明策略内置工具上的仅前台超时时长。
	fgTimeout time.Duration
	// memory 是可选的长期记忆工具集。
	memory toolset
	// todo 是统一待办队列工具集（含协调层处理的 todo__defer）。
	todo toolset
	// jobs 是后台任务管理工具集。
	jobs toolset
	// cron 是定时唤醒工具集。
	cron toolset
}

// foregroundOnlyToolset 为未显式声明超时策略的内置工具统一补齐仅允许前台执行的策略。
type foregroundOnlyToolset struct {
	// inner 是被包装的内置领域或协调工具集。
	inner toolset
	// fgTimeout 是仅允许前台执行的超时上限与默认值。
	fgTimeout time.Duration
}

// ListTools 复制工具定义并为未声明 Timeout 的条目补上仅前台超时策略。
func (w foregroundOnlyToolset) ListTools() []llmcontract.ToolSpec {
	src := w.inner.ListTools()
	if len(src) == 0 {
		return src
	}
	fg := foregroundOnlyPolicy(w.fgTimeout)
	out := make([]llmcontract.ToolSpec, len(src))
	for i, spec := range src {
		if spec.Timeout == nil {
			spec.Timeout = fg
		}
		out[i] = spec
	}
	return out
}

// Call 直接转发工具调用给底层工具集。
func (w foregroundOnlyToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	return w.inner.Call(ctx, call)
}

// newRunner 校验必填端口与超时策略，装配各领域包并构造内部 [runner]。
func newRunner(deps runnerDeps) (*runner, error) {
	cfg, defaultPolicy, err := validateRunnerDeps(deps)
	if err != nil {
		return nil, err
	}
	logger := deps.logger
	if logger == nil {
		logger = slog.Default()
	}

	var memSvc *memory.Service
	if deps.memory != nil {
		memSvc = memory.New(deps.memory, logger)
	}
	todoSvc := todo.New(deps.todo, logger)
	tlMgr := timeline.New(timeline.Config{
		SystemPrompt:       cfg.systemPrompt,
		TimelineLimit:      cfg.timelineLimit,
		CompactThreshold:   cfg.compactThreshold,
		MaxToolOutputBytes: cfg.maxToolOutputBytes,
	}, deps.timeline, logger)

	var sources map[string]mcpcontract.EventSource
	if len(deps.sources) > 0 {
		sources = maps.Clone(deps.sources)
	}
	domainWakeCh := make(chan struct{}, 1)
	r := &runner{
		cfg:               cfg,
		defaultToolPolicy: defaultPolicy,
		sources:           sources,
		model:             deps.model,
		memory:            memSvc,
		todo:              todoSvc,
		timeline:          tlMgr,
		logger:            logger,
		events:            deps.events,
		domainWakeCh:      domainWakeCh,
		wakeCh:            make(chan struct{}, 1),
	}
	sink := roundEventSink{r: r}
	jobMgr := job.New(resolveJobStore(deps), job.Options{
		MaxJobs: cfg.maxBackgroundJobs,
		WakeCh:  domainWakeCh,
		Events:  sink,
		Logger:  logger,
	})
	cronMgr := cron.New(resolveCronStore(deps), cron.Options{
		CancelTimeout: cfg.actionTimeout,
		RetryBackoff:  cfg.retryBackoff,
		WakeCh:        domainWakeCh,
		Events:        sink,
		Logger:        logger,
	})
	r.jobs = jobMgr
	r.cron = cronMgr
	r.toolsets = registerDefaultToolsets(deps.toolsets, builtinToolsets{
		fgTimeout: cfg.actionTimeout,
		memory:    memSvc,
		todo: &todoCoordinatorToolset{
			todo:            todoSvc,
			cron:            cronMgr,
			fgTimeout:       cfg.actionTimeout,
			logger:          logger,
			onTodoCreated:   func(item storecontract.TodoItem) { r.notePendingTodos([]storecontract.TodoItem{item}) },
			onTodoOut:       func(item storecontract.TodoItem) { r.emitTodo(eventlog.EventTodoOut, item) },
			onCronScheduled: func(entry storecontract.CronEntry) { r.emitCron(eventlog.EventCronSchedule, entry) },
		},
		jobs: &jobCoordinatorToolset{
			jobs:        jobMgr,
			onJobStatus: r.emitJob,
		},
		cron: &cronCoordinatorToolset{
			cron:        cronMgr,
			onScheduled: func(entry storecontract.CronEntry) { r.emitCron(eventlog.EventCronSchedule, entry) },
		},
	})
	if err := r.validateRegisteredTools(); err != nil {
		return nil, err
	}
	return r, nil
}

// validateRunnerDeps 校验必填端口并填充 [runnerConfig] 默认值与默认外部工具超时策略。
func validateRunnerDeps(deps runnerDeps) (runnerConfig, llmcontract.ToolTimeoutPolicy, error) {
	if deps.timeline == nil {
		return runnerConfig{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: timeline store is required", ErrInvalidConfig)
	}
	if deps.todo == nil {
		return runnerConfig{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: todo store is required", ErrInvalidConfig)
	}
	if deps.model == nil {
		return runnerConfig{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: model is required", ErrInvalidConfig)
	}
	cfg := deps.cfg
	if cfg.actionTimeout <= 0 {
		cfg.actionTimeout = defaultActionTimeout
	}
	if cfg.maxBackgroundJobs < 0 {
		return runnerConfig{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: max background jobs must be >= 0", ErrInvalidConfig)
	}
	if cfg.maxBackgroundJobs == 0 {
		cfg.maxBackgroundJobs = defaultMaxBackgroundJobs
	}
	if cfg.retryBackoff <= 0 {
		cfg.retryBackoff = defaultRetryBackoff
	}
	defaultPolicy := defaultExternalToolPolicy(cfg.actionTimeout)
	if cfg.defaultToolTimeout != nil {
		if err := validateToolTimeoutPolicy(*cfg.defaultToolTimeout); err != nil {
			return runnerConfig{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("botcore: default tool timeout: %w", err)
		}
		defaultPolicy = *cfg.defaultToolTimeout
	}
	return cfg, defaultPolicy, nil
}

// resolveJobStore 选定后台任务持久化存储：优先使用显式依赖，其次复用实现接口的 todo，最后回退内存实现。
func resolveJobStore(deps runnerDeps) storecontract.JobStore {
	if deps.jobs != nil {
		return deps.jobs
	}
	if js, ok := deps.todo.(storecontract.JobStore); ok {
		return js
	}
	return job.NewMemStore(deps.todo)
}

// resolveCronStore 选定定时唤醒持久化存储：优先使用显式依赖，其次复用实现接口的 todo，最后回退内存实现。
func resolveCronStore(deps runnerDeps) storecontract.CronStore {
	if deps.cron != nil {
		return deps.cron
	}
	if cs, ok := deps.todo.(storecontract.CronStore); ok {
		return cs
	}
	return cron.NewMemStore(deps.todo)
}

// registerDefaultToolsets 复制外部工具集并按需挂载内置 memory、todo、job 与 cron 工具集。
func registerDefaultToolsets(ext map[string]toolset, builtins builtinToolsets) map[string]toolset {
	out := make(map[string]toolset, len(ext)+4)
	maps.Copy(out, ext)
	if _, exists := out[defaultMemoryToolsetKey]; !exists && builtins.memory != nil {
		out[defaultMemoryToolsetKey] = foregroundOnlyToolset{inner: builtins.memory, fgTimeout: builtins.fgTimeout}
	}
	if _, exists := out[defaultTodoToolsetKey]; !exists && builtins.todo != nil {
		out[defaultTodoToolsetKey] = foregroundOnlyToolset{inner: builtins.todo, fgTimeout: builtins.fgTimeout}
	}
	if _, exists := out[defaultJobToolsetKey]; !exists && builtins.jobs != nil {
		out[defaultJobToolsetKey] = foregroundOnlyToolset{inner: builtins.jobs, fgTimeout: builtins.fgTimeout}
	}
	if _, exists := out[defaultCronToolsetKey]; !exists && builtins.cron != nil {
		out[defaultCronToolsetKey] = foregroundOnlyToolset{inner: builtins.cron, fgTimeout: builtins.fgTimeout}
	}
	return out
}

// validateRegisteredTools 校验全部已注册工具显式声明的超时策略。
func (r *runner) validateRegisteredTools() error {
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Timeout == nil {
				continue
			}
			if err := validateToolTimeoutPolicy(*spec.Timeout); err != nil {
				return fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
			}
		}
	}
	return nil
}

// effectiveToolPolicy 返回工具生效的超时策略并做兜底校验。
func (r *runner) effectiveToolPolicy(spec llmcontract.ToolSpec) (llmcontract.ToolTimeoutPolicy, error) {
	if spec.Timeout == nil {
		return r.defaultToolPolicy, nil
	}
	if err := validateToolTimeoutPolicy(*spec.Timeout); err != nil {
		return llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
	}
	return *spec.Timeout, nil
}

// listTools 聚合全部已注册 [toolset] 的工具，按名称排序去重并注入超时覆盖参数说明。
func (r *runner) listTools() []llmcontract.ToolSpec {
	seen := make(map[string]struct{})
	var out []llmcontract.ToolSpec
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if _, ok := seen[spec.Name]; ok {
				continue
			}
			seen[spec.Name] = struct{}{}
			policy := r.defaultToolPolicy
			if spec.Timeout != nil {
				policy = *spec.Timeout
			}
			out = append(out, injectTimeoutSchema(spec, policy))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// resolveTool 按字典序定位声明了 toolName 的工具集及其定义。
func (r *runner) resolveTool(toolName string) (toolset, llmcontract.ToolSpec, bool) {
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Name == toolName {
				return ts, spec, true
			}
		}
	}
	return nil, llmcontract.ToolSpec{}, false
}

// sortedToolsetKeys 返回有序工具集名称，保证自动路由与工具列表顺序稳定。
func (r *runner) sortedToolsetKeys() []string {
	keys := make([]string, 0, len(r.toolsets))
	for k := range r.toolsets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
