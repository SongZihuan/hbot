package engine

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"sort"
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
	// defaultMemoryToolsetKey 是内置记忆工具集的默认注册名。
	defaultMemoryToolsetKey = "memory"
	// defaultTodoToolsetKey 是内置待办工具集的默认注册名。
	defaultTodoToolsetKey = "todo"
	// defaultJobToolsetKey 是内置后台任务工具集的默认注册名。
	defaultJobToolsetKey = "job"
	// defaultCronToolsetKey 是内置定时唤醒工具集的默认注册名。
	defaultCronToolsetKey = "cron"
)

// Config 配置 [Engine] 的同步循环、工具超时、后台任务与时间线参数。
type Config struct {
	// BotID 是当前 Bot 标识，用于日志关联。
	BotID string
	// SystemPrompt 是宿主侧角色系统提示。
	SystemPrompt string
	// ActionTimeout 是兼容默认前台超时（及内置工具前台上限）；<=0 时默认 2 分钟。
	ActionTimeout time.Duration
	// MaxBackgroundJobs 是允许同时运行的后台任务上限；0 时默认 8，负数报 [ErrInvalidConfig]。
	MaxBackgroundJobs int
	// DefaultToolTimeout 可选；覆盖未声明 [llmcontract.ToolSpec.Timeout] 的外部/MCP 工具默认策略。
	DefaultToolTimeout *llmcontract.ToolTimeoutPolicy
	// RetryBackoff 是思考或待办加载失败后的基础退避时长；<=0 时默认 1 秒。
	RetryBackoff time.Duration
	// TimelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认 40。
	TimelineLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	CompactThreshold int
	// MaxToolOutputBytes 限制单次落盘工具输出字节数；<=0 时默认 16384。
	MaxToolOutputBytes int
}

// Deps 汇总构造 [Engine] 所需的外部端口依赖。
type Deps struct {
	// Config 是核心运行参数。
	Config Config
	// Timeline 必填；时间线与滚动摘要持久化存储。
	Timeline storecontract.TimelineStore
	// Todo 必填；统一持久化待办队列存储。
	Todo storecontract.TodoStore
	// Jobs 可选；后台任务持久化存储，为空时优先复用实现 [storecontract.JobStore] 的 Todo，否则回退内存实现。
	Jobs storecontract.JobStore
	// Cron 可选；定时唤醒持久化存储，为空时优先复用实现 [storecontract.CronStore] 的 Todo，否则回退内存实现。
	Cron storecontract.CronStore
	// Memory 可选；长期记忆持久化存储，非空时自动注入快照并注册 memory__* 工具集。
	Memory storecontract.MemoryStore
	// Sources 可选；按名称注册 0..N 个独立后台事件源。
	Sources map[string]mcpcontract.EventSource
	// Model 必填；推理模型端口。
	Model llmcontract.Model
	// Toolsets 可选；按名称注册 0..N 个外部工具集。
	Toolsets map[string]Toolset
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
	// Events 可选；结构化运行事件槽，为空时不记录事件。
	Events llmcontract.EventSink
}

// Engine 是同步常驻主循环实体，在 [New] 时完成静态装配，在 [Engine.Run] 期间驱动统一待办队列。
type Engine struct {
	// cfg 是已填充默认值的基础运行参数。
	cfg Config
	// defaultToolPolicy 是未显式声明超时策略的外部/MCP 工具的默认策略。
	defaultToolPolicy llmcontract.ToolTimeoutPolicy
	// sources 是按名称注册的后台事件源集合。
	sources map[string]mcpcontract.EventSource
	// model 是必填推理模型端口。
	model llmcontract.Model
	// toolsets 是按名称注册的全部工具集（含自动挂载的内置工具集）。
	toolsets map[string]Toolset
	// memory 是可选的内聚记忆服务，同时实现内置 memory__* 工具集。
	memory *memory.Service
	// todo 是内聚的统一待办队列服务，同时实现内置 todo__* 工具集。
	todo *todo.Service
	// jobs 是内聚的后台任务管理器，同时实现内置 job__* 工具集。
	jobs *job.Manager
	// cron 是内聚的定时唤醒调度器，同时实现内置 cron__* 工具集。
	cron *cron.Manager
	// timeline 是内聚的时间线与上下文管理器。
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
	// running 是原子运行门卫，防止同一 [Engine] 被并发重复调用 [Engine.Run]。
	running atomic.Bool
}

// New 校验必填端口与超时策略并构造 [Engine] 实体。
func New(deps Deps) (*Engine, error) {
	cfg, defaultPolicy, err := validateEngineDeps(deps)
	if err != nil {
		return nil, err
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	var memSvc *memory.Service
	if deps.Memory != nil {
		memSvc = memory.New(deps.Memory, logger)
	}
	todoSvc := todo.New(deps.Todo, logger)
	tlMgr := timeline.New(timeline.Config{
		SystemPrompt:       cfg.SystemPrompt,
		TimelineLimit:      cfg.TimelineLimit,
		CompactThreshold:   cfg.CompactThreshold,
		MaxToolOutputBytes: cfg.MaxToolOutputBytes,
	}, deps.Timeline, logger)

	var sources map[string]mcpcontract.EventSource
	if len(deps.Sources) > 0 {
		sources = maps.Clone(deps.Sources)
	}
	domainWakeCh := make(chan struct{}, 1)
	eng := &Engine{
		cfg:               cfg,
		defaultToolPolicy: defaultPolicy,
		sources:           sources,
		model:             deps.Model,
		memory:            memSvc,
		todo:              todoSvc,
		timeline:          tlMgr,
		logger:            logger,
		events:            deps.Events,
		domainWakeCh:      domainWakeCh,
		wakeCh:            make(chan struct{}, 1),
	}
	sink := roundEventSink{eng: eng}
	jobMgr := job.New(resolveJobStore(deps), job.Options{
		MaxJobs: cfg.MaxBackgroundJobs,
		WakeCh:  domainWakeCh,
		Events:  sink,
		Logger:  logger,
	})
	cronMgr := cron.New(resolveCronStore(deps), cron.Options{
		CancelTimeout: cfg.ActionTimeout,
		RetryBackoff:  cfg.RetryBackoff,
		WakeCh:        domainWakeCh,
		Events:        sink,
		Logger:        logger,
	})
	eng.jobs = jobMgr
	eng.cron = cronMgr
	eng.toolsets = registerDefaultToolsets(deps.Toolsets, builtinToolsets{
		fgTimeout: cfg.ActionTimeout,
		memory:    memSvc,
		todo: &todoCoordinatorToolset{
			todo:            todoSvc,
			cron:            cronMgr,
			fgTimeout:       cfg.ActionTimeout,
			logger:          logger,
			onTodoCreated:   func(item storecontract.TodoItem) { eng.notePendingTodos([]storecontract.TodoItem{item}) },
			onTodoOut:       func(item storecontract.TodoItem) { eng.emitTodo(eventTodoOut, item) },
			onCronScheduled: func(entry storecontract.CronEntry) { eng.emitCron(eventCronSchedule, entry) },
		},
		jobs: &jobCoordinatorToolset{
			jobs:        jobMgr,
			onJobStatus: eng.emitJob,
		},
		cron: &cronCoordinatorToolset{
			cron:        cronMgr,
			onScheduled: func(entry storecontract.CronEntry) { eng.emitCron(eventCronSchedule, entry) },
		},
	})
	if err := eng.validateRegisteredTools(); err != nil {
		return nil, err
	}
	return eng, nil
}

// validateEngineDeps 校验必填端口并填充 [Config] 默认值与默认外部工具超时策略。
func validateEngineDeps(deps Deps) (Config, llmcontract.ToolTimeoutPolicy, error) {
	if deps.Timeline == nil {
		return Config{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: timeline store is required", ErrInvalidConfig)
	}
	if deps.Todo == nil {
		return Config{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: todo store is required", ErrInvalidConfig)
	}
	if deps.Model == nil {
		return Config{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: model is required", ErrInvalidConfig)
	}
	cfg := deps.Config
	if cfg.ActionTimeout <= 0 {
		cfg.ActionTimeout = defaultActionTimeout
	}
	if cfg.MaxBackgroundJobs < 0 {
		return Config{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("%w: max background jobs must be >= 0", ErrInvalidConfig)
	}
	if cfg.MaxBackgroundJobs == 0 {
		cfg.MaxBackgroundJobs = defaultMaxBackgroundJobs
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = defaultRetryBackoff
	}
	defaultPolicy := defaultExternalToolPolicy(cfg.ActionTimeout)
	if cfg.DefaultToolTimeout != nil {
		if err := ValidateToolTimeoutPolicy(*cfg.DefaultToolTimeout); err != nil {
			return Config{}, llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("engine: default tool timeout: %w", err)
		}
		defaultPolicy = *cfg.DefaultToolTimeout
	}
	return cfg, defaultPolicy, nil
}

// resolveJobStore 选定后台任务持久化存储：优先使用显式依赖，其次复用实现接口的 Todo，最后回退内存实现。
func resolveJobStore(deps Deps) storecontract.JobStore {
	if deps.Jobs != nil {
		return deps.Jobs
	}
	if js, ok := deps.Todo.(storecontract.JobStore); ok {
		return js
	}
	return job.NewMemStore(deps.Todo)
}

// resolveCronStore 选定定时唤醒持久化存储：优先使用显式依赖，其次复用实现接口的 Todo，最后回退内存实现。
func resolveCronStore(deps Deps) storecontract.CronStore {
	if deps.Cron != nil {
		return deps.Cron
	}
	if cs, ok := deps.Todo.(storecontract.CronStore); ok {
		return cs
	}
	return cron.NewMemStore(deps.Todo)
}

// validateRegisteredTools 校验全部已注册工具显式声明的超时策略。
func (e *Engine) validateRegisteredTools() error {
	for _, k := range e.sortedToolsetKeys() {
		ts := e.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Timeout == nil {
				continue
			}
			if err := ValidateToolTimeoutPolicy(*spec.Timeout); err != nil {
				return fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
			}
		}
	}
	return nil
}

// effectiveToolPolicy 返回工具生效的超时策略并做兜底校验。
func (e *Engine) effectiveToolPolicy(spec llmcontract.ToolSpec) (llmcontract.ToolTimeoutPolicy, error) {
	if spec.Timeout == nil {
		return e.defaultToolPolicy, nil
	}
	if err := ValidateToolTimeoutPolicy(*spec.Timeout); err != nil {
		return llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
	}
	return *spec.Timeout, nil
}

// Run 启动后台事件源并运行同步常驻主循环，直至 ctx 取消。
//
// 若引擎已在运行中，会立即返回 [ErrAlreadyRunning]；启动时加载待办失败也会直接返回错误。
func (e *Engine) Run(ctx context.Context) error {
	if !e.running.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	defer e.running.Store(false)
	return e.runLoop(ctx)
}

// listTools 聚合全部已注册 [Toolset] 的工具，按名称排序去重并注入超时覆盖参数说明。
func (e *Engine) listTools() []llmcontract.ToolSpec {
	seen := make(map[string]struct{})
	var out []llmcontract.ToolSpec
	for _, k := range e.sortedToolsetKeys() {
		ts := e.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if _, ok := seen[spec.Name]; ok {
				continue
			}
			seen[spec.Name] = struct{}{}
			policy := e.defaultToolPolicy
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
func (e *Engine) resolveTool(toolName string) (Toolset, llmcontract.ToolSpec, bool) {
	for _, k := range e.sortedToolsetKeys() {
		ts := e.toolsets[k]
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
func (e *Engine) sortedToolsetKeys() []string {
	keys := make([]string, 0, len(e.toolsets))
	for k := range e.toolsets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
