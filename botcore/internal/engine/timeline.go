package engine

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"
)

// kernelProtocolPrompt 是极简内核协作协议，约束模型通过工具对外行动并显式确认收件箱。
const kernelProtocolPrompt = `You are a single continuously running digital employee.
- User messages are observations (external events or harness notes), not traditional chat turns.
- Your plain text output is internal reasoning/notes and is NOT sent externally; use tools to reply or take external action.
- Every delivered inbox event has a numeric inbox_id. Call ` + ToolInboxMarkRead + ` with its inbox_id once handled before finishing.
- Use memory__* tools to maintain long-term Markdown memory (e.g. AGENTS.md) and todo__* tools to track active cross-channel tasks.`

// compactSystemPrompt 是滚动压缩摘要的系统提示。
const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve unresolved tasks, IDs (chat_id, run_id, task_id, event_id), decisions, key facts, and lessons learned.
Respond concisely with plain text only.`

// timelineConfig 配置 [timelineManager] 的窗口与截断参数。
type timelineConfig struct {
	// systemPrompt 是宿主提供的角色系统提示。
	systemPrompt string
	// timelineLimit 是读取活跃时间线的条数上限；<=0 时默认 40。
	timelineLimit int
	// compactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认 50。
	compactThreshold int
	// maxToolOutputBytes 限制单次落盘工具输出字节数；<=0 时默认 16384。
	maxToolOutputBytes int
	// memory 可选；非空时在每次思考前把记忆快照注入系统提示。
	memory *memoryService
	// todo 可选；非空时在每次思考前把活跃待办快照注入系统提示。
	todo *todoService
}

// timelineManager 负责单一连续时间线的上下文组装、写入提交与滚动摘要压缩。
type timelineManager struct {
	// cfg 是已填充默认值的时间线参数。
	cfg timelineConfig
	// store 是持久化时间线与摘要存储端口。
	store TimelineStore
	// logger 是结构化日志器。
	logger *slog.Logger
}

// newTimelineManager 构造 [timelineManager]。
func newTimelineManager(cfg timelineConfig, store TimelineStore, logger *slog.Logger) *timelineManager {
	if cfg.timelineLimit <= 0 {
		cfg.timelineLimit = 40
	}
	if cfg.compactThreshold <= 0 {
		cfg.compactThreshold = 50
	}
	if cfg.maxToolOutputBytes <= 0 {
		cfg.maxToolOutputBytes = 16384
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &timelineManager{cfg: cfg, store: store, logger: logger}
}

// build 组装系统提示、历史摘要、活跃时间线及尚未落盘的待观察事件。
//
// pending 只附加在本次 [ThinkRequest.Messages] 末尾，不会提前落盘。
func (m *timelineManager) build(ctx context.Context, pending []Observation, tools []ToolSpec) (ThinkRequest, error) {
	systemParts := []string{kernelProtocolPrompt}
	if u := strings.TrimSpace(m.cfg.systemPrompt); u != "" {
		systemParts = append(systemParts, u)
	}
	if m.cfg.memory != nil {
		if snap := strings.TrimSpace(m.cfg.memory.ContextSnapshot(ctx)); snap != "" {
			systemParts = append(systemParts, snap)
		}
	}
	if m.cfg.todo != nil {
		if snap := strings.TrimSpace(m.cfg.todo.ActiveSnapshot(ctx)); snap != "" {
			systemParts = append(systemParts, snap)
		}
	}
	system := strings.Join(systemParts, "\n\n---\n\n")
	var msgs []Message
	sum, err := m.store.LoadSummary(ctx)
	if err != nil {
		return ThinkRequest{}, fmt.Errorf("engine: load summary: %w", err)
	}
	if sum != nil && strings.TrimSpace(sum.Summary) != "" {
		msgs = append(msgs, Message{
			Role:    RoleAssistant,
			Content: "[Recent timeline summary]\n" + sum.Summary,
		})
	}
	active, err := m.store.ListActiveTimeline(ctx, m.cfg.timelineLimit)
	if err != nil {
		return ThinkRequest{}, fmt.Errorf("engine: list active timeline: %w", err)
	}
	msgs = append(msgs, active...)
	if len(pending) > 0 {
		msgs = append(msgs, Message{
			Role:      RoleUser,
			Content:   formatObservations(time.Now().Format(time.RFC3339), pending),
			CreatedAt: time.Now().UTC(),
		})
	}
	return ThinkRequest{System: system, Messages: msgs, Tools: tools}, nil
}

// commitThink 在思考成功后依次落盘待观察事件与助手回复。
func (m *timelineManager) commitThink(ctx context.Context, pending []Observation, thought string, calls []ToolCall) error {
	if len(pending) > 0 {
		if _, err := m.store.AppendTimeline(ctx, Message{
			Role:      RoleUser,
			Content:   formatObservations(time.Now().Format(time.RFC3339), pending),
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			return err
		}
	}
	_, err := m.store.AppendTimeline(ctx, Message{
		Role:      RoleAssistant,
		Content:   thought,
		ToolCalls: calls,
		CreatedAt: time.Now().UTC(),
	})
	return err
}

// appendToolResult 按字节上限截断工具输出并写入时间线。
func (m *timelineManager) appendToolResult(ctx context.Context, tr ToolResult) error {
	tr.Content = TruncateUTF8(tr.Content, m.cfg.maxToolOutputBytes)
	_, err := m.store.AppendTimeline(ctx, Message{
		Role:       RoleTool,
		ToolResult: &tr,
		CreatedAt:  time.Now().UTC(),
	})
	return err
}

// appendNote 向时间线追加一条内部提示消息。
func (m *timelineManager) appendNote(ctx context.Context, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	_, err := m.store.AppendTimeline(ctx, Message{
		Role:      RoleUser,
		Content:   text,
		CreatedAt: time.Now().UTC(),
	})
	return err
}

// compact 在活跃时间线超过阈值时使用 model 把较早一半压缩进滚动摘要；失败只记警告日志。
func (m *timelineManager) compact(ctx context.Context, model Model) {
	if m.cfg.compactThreshold <= 0 || model == nil {
		return
	}
	active, err := m.store.ListActiveTimeline(ctx, m.cfg.compactThreshold+1)
	if err != nil || len(active) <= m.cfg.compactThreshold {
		return
	}
	cut := len(active) / 2
	if cut <= 0 {
		return
	}
	older := active[:cut]
	cutID := older[len(older)-1].ID
	prevSum, _ := m.store.LoadSummary(ctx)
	prompt := buildCompactPrompt(prevSum, older)

	compactCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := model.Generate(compactCtx, ThinkRequest{
		System:    compactSystemPrompt,
		Messages:  []Message{{Role: RoleUser, Content: prompt}},
		MaxTokens: 512,
	})
	if err != nil || resp == nil || strings.TrimSpace(resp.Content) == "" {
		m.logger.Warn("engine: timeline compaction skipped", "err", err)
		return
	}
	steps := 1
	if prevSum != nil {
		steps += prevSum.StepCount
	}
	if err := m.store.CompactTimeline(ctx, cutID, TimelineSummary{
		Summary:       TruncateUTF8(strings.TrimSpace(resp.Content), 2048),
		CompactedUpTo: cutID,
		StepCount:     steps,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		m.logger.Warn("engine: persist compacted summary failed", "err", err)
	}
}

// buildCompactPrompt 构造合并旧摘要与待压缩时间线的提示词。
func buildCompactPrompt(prevSum *TimelineSummary, older []Message) string {
	var b strings.Builder
	if prevSum != nil && strings.TrimSpace(prevSum.Summary) != "" {
		b.WriteString("Previous summary:\n")
		b.WriteString(prevSum.Summary)
		b.WriteString("\n\n")
	}
	b.WriteString("Earlier entries to merge:\n")
	for _, msg := range older {
		b.WriteString(string(msg.Role))
		b.WriteString(": ")
		if msg.ToolResult != nil {
			b.WriteString(msg.ToolResult.Name)
			b.WriteString(" => ")
			b.WriteString(TruncateUTF8(msg.ToolResult.Content, 300))
		} else {
			b.WriteString(TruncateUTF8(msg.Content, 400))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// formatObservations 把一批待观察事件格式化为模型可读的 user 消息。
func formatObservations(nowStr string, batch []Observation) string {
	var b strings.Builder
	b.WriteString("[now: ")
	b.WriteString(nowStr)
	b.WriteString("]\n")
	for _, ev := range batch {
		fmt.Fprintf(&b, "\n[event inbox_id=%d endpoint=%s name=%s id=%s]\n", ev.ID, ev.EndpointID, ev.EventName, ev.EventID)
		if len(ev.RawData) > 0 {
			b.WriteString(string(ev.RawData))
		} else {
			b.WriteString(ev.Text)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// TruncateUTF8 按 UTF-8 字符边界截断 s；maxBytes <=0 或未超长时原样返回。
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}
