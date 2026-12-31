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
)

const (
	// defaultInboxToolsetKey 是内置收件箱工具集的默认注册名。
	defaultInboxToolsetKey = "inbox"
	// defaultMemoryToolsetKey 是内置记忆工具集的默认注册名。
	defaultMemoryToolsetKey = "memory"
	// defaultTodoToolsetKey 是内置待办工具集的默认注册名。
	defaultTodoToolsetKey = "todo"
)

// Config 配置 [Engine] 的调度、时间线与收件箱参数。
type Config struct {
	// BotID 是当前 Bot 标识，用于日志关联。
	BotID string
	// SystemPrompt 是宿主侧角色系统提示。
	SystemPrompt string
	// ActionTimeout 是单个动作协程的最大执行时间；<=0 时默认 2 分钟。
	ActionTimeout time.Duration
	// TimelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认 40。
	TimelineLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	CompactThreshold int
	// MaxToolOutputBytes 限制单次落盘工具输出字节数；<=0 时默认 16384。
	MaxToolOutputBytes int
	// MaxInboxAttempts 是未读事件失败重试上限；<=0 时默认 3。
	MaxInboxAttempts int
}

// Deps 汇总构造 [Engine] 所需的外部端口依赖。
type Deps struct {
	// Config 是核心运行参数。
	Config Config
	// Store 必填；组合时间线与收件箱持久化存储。
	Store Store
	// Memory 可选；长期记忆持久化存储，非空时自动注入快照并注册 memory__* 工具集。
	Memory MemoryStore
	// Todo 可选；待办任务持久化存储，非空时自动注入活跃快照并注册 todo__* 工具集。
	Todo TodoStore
	// Sources 可选；按名称注册 0..N 个独立事件源。
	Sources map[string]EventSource
	// Model 必填；推理模型端口。
	Model Model
	// Toolsets 可选；按名称注册 0..N 个外部工具集。
	Toolsets map[string]Toolset
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Engine 是核心调度实体，在 [New] 时完成静态装配，并在 [Engine.Run] 期间维护单实例运行态与生命周期控制。
type Engine struct {
	// cfg 是已填充默认值的基础运行参数。
	cfg Config
	// sources 是按名称注册的事件源集合。
	sources map[string]EventSource
	// model 是必填推理模型端口。
	model Model
	// toolsets 是按名称注册的全部工具集（含自动挂载的内置工具集）。
	toolsets map[string]Toolset
	// inbox 是内聚的收件箱服务，同时实现内置 inbox__* 工具集。
	inbox *inboxService
	// memory 是可选的内聚记忆服务，同时实现内置 memory__* 工具集。
	memory *memoryService
	// todo 是可选的内聚待办服务，同时实现内置 todo__* 工具集。
	todo *todoService
	// timeline 是内聚的时间线与上下文管理器。
	timeline *timelineManager
	// logger 是结构化日志器。
	logger *slog.Logger

	// running 是原子运行门卫，防止同一 [Engine] 被并发重复调用 [Engine.Run]。
	running atomic.Bool
	// track 对称跟踪本次运行派生的活跃 O/T/A 协程句柄与动作超时（仅事件循环单协程读写）。
	track *taskTracker
	// eventCh 汇聚本次运行全部 O/T/A 协程与内部定时/自举事件。
	eventCh chan Event
	// wg 等待本次运行派生的全部 O/T/A 协程退出完毕。
	wg sync.WaitGroup
	// gateRejects 统计本次运行连续触发 [SleepGateMarker] 驳回的次数（仅事件循环单协程读写）。
	gateRejects int
}

// New 校验必填端口并构造不可变 [Engine] 实体。
func New(deps Deps) (*Engine, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("%w: store is required", ErrInvalidConfig)
	}
	if deps.Model == nil {
		return nil, fmt.Errorf("%w: model is required", ErrInvalidConfig)
	}
	cfg := deps.Config
	if cfg.ActionTimeout <= 0 {
		cfg.ActionTimeout = 2 * time.Minute
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	inboxSvc := newInboxService(deps.Store, cfg.MaxInboxAttempts)
	var memSvc *memoryService
	if deps.Memory != nil {
		memSvc = newMemoryService(deps.Memory, logger)
	}
	var todoSvc *todoService
	if deps.Todo != nil {
		todoSvc = newTodoService(deps.Todo, logger)
	}
	tlMgr := newTimelineManager(timelineConfig{
		systemPrompt:       cfg.SystemPrompt,
		timelineLimit:      cfg.TimelineLimit,
		compactThreshold:   cfg.CompactThreshold,
		maxToolOutputBytes: cfg.MaxToolOutputBytes,
		memory:             memSvc,
		todo:               todoSvc,
	}, deps.Store, logger)

	var sources map[string]EventSource
	if len(deps.Sources) > 0 {
		sources = maps.Clone(deps.Sources)
	}
	toolsets := registerDefaultToolsets(deps.Toolsets, inboxSvc, memSvc, todoSvc)
	return &Engine{
		cfg:      cfg,
		sources:  sources,
		model:    deps.Model,
		toolsets: toolsets,
		inbox:    inboxSvc,
		memory:   memSvc,
		todo:     todoSvc,
		timeline: tlMgr,
		logger:   logger,
	}, nil
}

// registerDefaultToolsets 复制外部工具集并按需挂载内置 inbox、memory 与 todo 工具集。
func registerDefaultToolsets(ext map[string]Toolset, inbox *inboxService, mem *memoryService, todo *todoService) map[string]Toolset {
	out := make(map[string]Toolset, len(ext)+3)
	maps.Copy(out, ext)
	if _, exists := out[defaultInboxToolsetKey]; !exists && inbox != nil {
		out[defaultInboxToolsetKey] = inbox
	}
	if _, exists := out[defaultMemoryToolsetKey]; !exists && mem != nil {
		out[defaultMemoryToolsetKey] = mem
	}
	if _, exists := out[defaultTodoToolsetKey]; !exists && todo != nil {
		out[defaultTodoToolsetKey] = todo
	}
	return out
}

// Run 初始化单实例运行态，重装未读观察并驱动 O/T/A 主循环直至 ctx 取消。
//
// 若引擎已在运行中，会立即返回 [ErrAlreadyRunning]。
func (e *Engine) Run(ctx context.Context) error {
	if !e.running.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	defer e.running.Store(false)

	e.initLoop()
	defer e.shutdownLoop()
	return e.runLoop(ctx)
}

// listTools 聚合全部已注册 [Toolset] 的工具并按名称排序去重。
func (e *Engine) listTools() []ToolSpec {
	seen := make(map[string]struct{})
	var out []ToolSpec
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
			out = append(out, spec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// resolveToolset 按字典序定位声明了 toolName 的工具集。
func (e *Engine) resolveToolset(toolName string) Toolset {
	for _, k := range e.sortedToolsetKeys() {
		ts := e.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Name == toolName {
				return ts
			}
		}
	}
	return nil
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
