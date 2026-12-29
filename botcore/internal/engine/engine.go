package engine

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"time"
)

const (
	// defaultModelKey 是未显式指定模型时优先选用的注册名。
	defaultModelKey = "default"
	// defaultInboxToolsetKey 是内置收件箱工具集的默认注册名。
	defaultInboxToolsetKey = "inbox"
)

// Config 配置 [Engine] 的调度、时间线与收件箱参数。
type Config struct {
	// BotID 是当前 Bot 标识，传入状态视图与日志。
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
	// Sources 可选；按名称注册 0..N 个独立事件源。
	Sources map[string]EventSource
	// Models 必填；至少注册 1 个非空 [Model]。
	Models map[string]Model
	// Toolsets 可选；按名称注册 0..N 个工具集，未提供 "inbox" 时自动注册内置收件箱工具集。
	Toolsets map[string]Toolset
	// Program 必填；编排决策程序端口。
	Program Program
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Engine 是不可变的核心调度实体，在 [New] 时完成静态装配；每次 [Engine.Run] 现场创建 [runContext]。
type Engine struct {
	// cfg 是已填充默认值的基础运行参数。
	cfg Config
	// sources 是按名称注册的事件源集合。
	sources map[string]EventSource
	// models 是按名称注册的推理模型集合。
	models map[string]Model
	// defaultModel 是指令未显式指定模型名时使用的默认注册名。
	defaultModel string
	// toolsets 是按名称注册的全部工具集（含自动挂载的内置收件箱工具集）。
	toolsets map[string]Toolset
	// program 是必填编排决策程序端口。
	program Program
	// inbox 是内聚的收件箱服务，同时实现内置 inbox__* 工具集。
	inbox *inboxService
	// timeline 是内聚的时间线与上下文管理器。
	timeline *timelineManager
	// logger 是结构化日志器。
	logger *slog.Logger
}

// New 校验必填端口并构造不可变 [Engine] 实体。
func New(deps Deps) (*Engine, error) {
	if deps.Store == nil {
		return nil, fmt.Errorf("%w: store is required", ErrInvalidConfig)
	}
	if deps.Program == nil {
		return nil, fmt.Errorf("%w: program is required", ErrInvalidConfig)
	}
	models, defaultKey, err := normalizeModels(deps.Models)
	if err != nil {
		return nil, err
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
	tlMgr := newTimelineManager(timelineConfig{
		systemPrompt:       cfg.SystemPrompt,
		timelineLimit:      cfg.TimelineLimit,
		compactThreshold:   cfg.CompactThreshold,
		maxToolOutputBytes: cfg.MaxToolOutputBytes,
	}, deps.Store, logger)

	var sources map[string]EventSource
	if len(deps.Sources) > 0 {
		sources = maps.Clone(deps.Sources)
	}
	toolsets := make(map[string]Toolset, len(deps.Toolsets)+1)
	maps.Copy(toolsets, deps.Toolsets)
	if _, exists := toolsets[defaultInboxToolsetKey]; !exists {
		toolsets[defaultInboxToolsetKey] = inboxSvc
	}
	return &Engine{
		cfg:          cfg,
		sources:      sources,
		models:       models,
		defaultModel: defaultKey,
		toolsets:     toolsets,
		program:      deps.Program,
		inbox:        inboxSvc,
		timeline:     tlMgr,
		logger:       logger,
	}, nil
}

// normalizeModels 过滤空模型并确定默认注册名（优先 "default"，否则按字典序取首个）。
func normalizeModels(in map[string]Model) (map[string]Model, string, error) {
	out := make(map[string]Model, len(in))
	keys := make([]string, 0, len(in))
	for k, m := range in {
		if m == nil {
			continue
		}
		out[k] = m
		keys = append(keys, k)
	}
	if len(out) == 0 {
		return nil, "", fmt.Errorf("%w: at least one model is required", ErrInvalidConfig)
	}
	if _, ok := out[defaultModelKey]; ok {
		return out, defaultModelKey, nil
	}
	sort.Strings(keys)
	return out, keys[0], nil
}

// Run 为本次执行装配独立 [runContext]，重装未读观察并驱动 O/T/A 主循环直至 ctx 取消。
func (e *Engine) Run(ctx context.Context) error {
	rc := e.newRunContext()

	e.inbox.reset()
	if n, err := e.inbox.loadUnread(ctx); err != nil {
		e.logger.Warn("engine: load unread inbox failed", "err", err)
	} else if n > 0 {
		rc.enqueueEvent(Event{Kind: EventInternal, Name: EventNameKick})
	}
	return rc.run(ctx)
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

// resolveModel 按名称查找已注册模型；name 为空时返回默认模型。
func (e *Engine) resolveModel(name string) (string, Model, bool) {
	if name == "" {
		name = e.defaultModel
	}
	m, ok := e.models[name]
	return name, m, ok
}

// resolveToolset 优先按显式 toolsetName 查找，否则按字典序定位声明了 toolName 的工具集。
func (e *Engine) resolveToolset(toolsetName, toolName string) Toolset {
	if toolsetName != "" {
		return e.toolsets[toolsetName]
	}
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
