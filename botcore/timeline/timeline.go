package timeline

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// MaxPromptTodos 限制单次思考临时消息中展开的待办条数；主循环判空与恢复不设上限。
const MaxPromptTodos = 50

// Config 配置 [Manager] 的窗口与截断参数。
type Config struct {
	// SystemPrompt 是宿主提供的角色系统提示。
	SystemPrompt string
	// TimelineLimit 是读取活跃时间线的条数上限；<=0 时默认 40。
	TimelineLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	CompactThreshold int
	// MaxToolOutputBytes 限制单次落盘工具输出字节数；<=0 时默认 16384。
	MaxToolOutputBytes int
}

// BuildInput 汇总单次思考请求组装所需的临时上下文参数。
type BuildInput struct {
	// Pending 是当前处于 pending 状态的待办列表。
	Pending []storecontract.TodoItem
	// Reminded 是上一轮已被唤醒但仍未处理、需在本轮附带明确提醒的待办 ID 集合。
	Reminded map[string]struct{}
	// MemorySnapshot 是调用方预先从 memory 读取的上下文快照，为空时不注入。
	MemorySnapshot string
}

// BuildResult 保存 [Manager.Build] 组装的系统提示与时间线消息。
type BuildResult struct {
	// System 是拼装后的完整系统提示。
	System string
	// Messages 是按顺序拼装的摘要、活跃时间线及待办临时视图消息。
	Messages []storecontract.TimelineMessage
}

// Manager 负责单一连续时间线的上下文组装、写入提交与滚动摘要压缩。
type Manager struct {
	// cfg 是已填充默认值的时间线参数。
	cfg Config
	// store 是持久化时间线与摘要存储端口。
	store storecontract.TimelineStore
	// logger 是结构化日志器。
	logger *slog.Logger
	// lastPendingKey 是最近一次已落盘的待办视图指纹，用于避免连续重复写入相同视图。
	lastPendingKey string
}

// New 构造 [Manager]。
func New(cfg Config, store storecontract.TimelineStore, logger *slog.Logger) *Manager {
	if cfg.TimelineLimit <= 0 {
		cfg.TimelineLimit = 40
	}
	if cfg.CompactThreshold <= 0 {
		cfg.CompactThreshold = 50
	}
	if cfg.MaxToolOutputBytes <= 0 {
		cfg.MaxToolOutputBytes = 16384
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{cfg: cfg, store: store, logger: logger}
}

// Build 组装系统提示、历史摘要、活跃时间线及当前待办临时视图。
//
// pending 与未处理提醒只附加在返回的 Messages 末尾，不会提前落盘污染时间线。
func (m *Manager) Build(ctx context.Context, in BuildInput) (BuildResult, error) {
	systemParts := []string{kernelProtocolPrompt}
	if u := strings.TrimSpace(m.cfg.SystemPrompt); u != "" {
		systemParts = append(systemParts, u)
	}
	if snap := strings.TrimSpace(in.MemorySnapshot); snap != "" {
		systemParts = append(systemParts, snap)
	}
	system := strings.Join(systemParts, "\n\n---\n\n")

	var msgs []storecontract.TimelineMessage
	sum, err := m.store.LoadSummary(ctx)
	if err != nil {
		return BuildResult{}, fmt.Errorf("timeline: load summary: %w", err)
	}
	if sum != nil && strings.TrimSpace(sum.Summary) != "" {
		msgs = append(msgs, storecontract.TimelineMessage{
			Role:    string(llmcontract.RoleAssistant),
			Content: "[Recent timeline summary]\n" + sum.Summary,
		})
	}
	active, err := m.store.ListActiveTimeline(ctx, m.cfg.TimelineLimit)
	if err != nil {
		return BuildResult{}, fmt.Errorf("timeline: list active timeline: %w", err)
	}
	msgs = append(msgs, active...)
	if len(in.Pending) > 0 {
		msgs = append(msgs, storecontract.TimelineMessage{
			Role:      string(llmcontract.RoleUser),
			Content:   formatPendingTodos(time.Now().Format(time.RFC3339), in.Pending, in.Reminded),
			CreatedAt: time.Now().UTC(),
		})
	}
	return BuildResult{System: system, Messages: msgs}, nil
}

// CommitThink 在思考成功后依次落盘本次看到的待办视图与助手消息。
//
// 待办视图只作为临时消息交给模型，若不落盘，待办被关闭后其内容只存在于工具结果中；
// 工具结果写入失败或进程中断时，事件内容会从后续上下文中消失。因此这里先把视图写入时间线，
// 与上一次已落盘的视图相同时跳过。视图落盘失败时直接返回，调用方不会执行对应工具。
// 助手内容与工具调用均为空时不写入空助手消息。
func (m *Manager) CommitThink(ctx context.Context, pending []storecontract.TodoItem, assistant storecontract.TimelineMessage) error {
	if err := m.persistPendingSnapshot(ctx, pending); err != nil {
		return err
	}
	if strings.TrimSpace(assistant.Content) == "" && len(assistant.ToolCalls) == 0 {
		return nil
	}
	if assistant.Role == "" {
		assistant.Role = string(llmcontract.RoleAssistant)
	}
	if assistant.CreatedAt.IsZero() {
		assistant.CreatedAt = time.Now().UTC()
	}
	_, err := m.store.AppendTimeline(ctx, assistant)
	return err
}

// persistPendingSnapshot 把本次思考看到的待办视图作为 user 消息写入时间线；视图未变化时跳过。
func (m *Manager) persistPendingSnapshot(ctx context.Context, pending []storecontract.TodoItem) error {
	if len(pending) == 0 {
		return nil
	}
	key := pendingSnapshotKey(pending)
	if key == m.lastPendingKey {
		return nil
	}
	if _, err := m.store.AppendTimeline(ctx, storecontract.TimelineMessage{
		Role:      string(llmcontract.RoleUser),
		Content:   formatPendingTodos(time.Now().Format(time.RFC3339), pending, nil),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("timeline: persist pending todo snapshot: %w", err)
	}
	m.lastPendingKey = key
	return nil
}

// pendingSnapshotKey 生成与当前时间无关的待办视图指纹。
func pendingSnapshotKey(pending []storecontract.TodoItem) string {
	var b strings.Builder
	for _, item := range pending {
		fmt.Fprintf(&b, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x01",
			item.ID, item.Source, item.EventName, item.EventID, item.Title, item.Detail)
	}
	return b.String()
}

// AppendToolResult 按字节上限截断工具输出并写入时间线。
func (m *Manager) AppendToolResult(ctx context.Context, msg storecontract.TimelineMessage) error {
	if msg.ToolResult != nil {
		tr := *msg.ToolResult
		tr.Content = truncateUTF8(tr.Content, m.cfg.MaxToolOutputBytes)
		msg.ToolResult = &tr
	}
	if msg.Role == "" {
		msg.Role = string(llmcontract.RoleTool)
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	_, err := m.store.AppendTimeline(ctx, msg)
	return err
}

// truncateUTF8 按 UTF-8 字符边界截断 s；maxBytes <=0 或未超长时原样返回。
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}
