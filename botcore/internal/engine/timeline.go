package engine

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

const (
	// maxPromptTodos 限制单次思考临时消息中展开的待办条数；主循环判空与恢复不设上限。
	maxPromptTodos = 50
	// maxTodoDetailPromptBytes 限制单条待办详情在临时提示中的最大字节数。
	maxTodoDetailPromptBytes = 4096
	// unhandledTodoReminder 是上一轮已唤醒但仍未处理待办在下一轮附带的明确提醒文案。
	unhandledTodoReminder = "这条待办尚未处理，请清掉或挂 cron 延后"
)

// kernelProtocolPrompt 是极简内核协作协议，约束模型通过工具对外行动并显式关闭待办。
const kernelProtocolPrompt = `You are a single continuously running digital employee.
- External events, scheduled wakeups, and self-created tasks all arrive in one persistent pending todo queue.
- Your plain text output is internal reasoning/notes and is NOT sent externally; use tools to reply or take external action.
- Reading or handling a todo does NOT remove it from the queue; you will keep being woken up while any pending todo remains.
- Every pending todo has two exits: resolve and clear it with todo__complete (done) / todo__abandon (abandoned), or defer it to a future cron wakeup and clear the current item with todo__defer (or cron__schedule plus clearing the todo).
- Any todo woken up in the previous round that remains pending will be kept in the queue and explicitly reminded in the next round. The engine has no wake limit, dead-letter queue, auto-defer, or todo backoff.
- For future tasks or follow-up reminders, schedule a persisted cron entry with cron__schedule (inspect with cron__list, cancel with cron__cancel, check current time with cron__now).
- Long-running tool calls may hand off to background and return a running receipt with job_id; their final result arrives as a new todo event. Use job__status or job__cancel to manage background jobs.
- If a new event arrives while a foreground tool is running (urgent thinking), background-capable tools hand off immediately with a job_id receipt, foreground-only tools are cancelled without waiting ("side effects uncertain"), and remaining unexecuted calls in the same step are recorded as skipped paired results so you can handle the new event right away.
- Use memory__* tools to maintain long-term Markdown memory (e.g. AGENTS.md).`

// compactSystemPrompt 是滚动压缩摘要的系统提示。
const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve unresolved tasks, IDs (chat_id, run_id, task_id, todo_id, event_id), decisions, key facts, and lessons learned.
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
}

// timelineManager 负责单一连续时间线的上下文组装、写入提交与滚动摘要压缩。
type timelineManager struct {
	// cfg 是已填充默认值的时间线参数。
	cfg timelineConfig
	// store 是持久化时间线与摘要存储端口。
	store storecontract.TimelineStore
	// logger 是结构化日志器。
	logger *slog.Logger
	// lastPendingKey 是最近一次已落盘的待办视图指纹，用于避免连续重复写入相同视图。
	lastPendingKey string
	// lastSystem 是最近一次已写入事件日志的系统提示词全文。
	lastSystem string
	// lastLoggedMsgID 是最近一次成功落盘的 round_messages 已覆盖的最大时间线消息编号。
	lastLoggedMsgID int64
	// lastSummary 是最近一次成功落盘时写入 round_messages 的滚动摘要。
	lastSummary string
	// lastPendingView 是最近一次成功落盘时待办临时视图的指纹，不含时钟行。
	lastPendingView string
	// events 是可选的结构化运行事件槽。
	events llmcontract.EventSink
}

// newTimelineManager 构造 [timelineManager]。
func newTimelineManager(cfg timelineConfig, store storecontract.TimelineStore, logger *slog.Logger) *timelineManager {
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

// thinkBuildInput 汇总单次思考请求组装所需的临时上下文参数。
type thinkBuildInput struct {
	// pending 是当前处于 pending 状态的待办列表。
	pending []storecontract.TodoItem
	// reminded 是上一轮已被唤醒但仍未处理、需在本轮附带明确提醒的待办 ID 集合。
	reminded map[string]struct{}
	// memorySnapshot 是调用方预先从 memory 读取的上下文快照，为空时不注入。
	memorySnapshot string
}

// timelineBuildResult 保存 [timelineManager.build] 组装的系统提示与时间线消息。
type timelineBuildResult struct {
	// system 是拼装后的完整系统提示。
	system string
	// messages 是按顺序拼装的摘要、活跃时间线及待办临时视图消息。
	messages []storecontract.TimelineMessage
}

// build 组装系统提示、历史摘要、活跃时间线及当前待办临时视图。
//
// pending 与未处理提醒只附加在返回的 Messages 末尾，不会提前落盘污染时间线。
func (m *timelineManager) build(ctx context.Context, in thinkBuildInput) (timelineBuildResult, error) {
	systemParts := []string{kernelProtocolPrompt}
	if u := strings.TrimSpace(m.cfg.systemPrompt); u != "" {
		systemParts = append(systemParts, u)
	}
	if snap := strings.TrimSpace(in.memorySnapshot); snap != "" {
		systemParts = append(systemParts, snap)
	}
	system := strings.Join(systemParts, "\n\n---\n\n")

	var msgs []storecontract.TimelineMessage
	sum, err := m.store.LoadSummary(ctx)
	if err != nil {
		return timelineBuildResult{}, fmt.Errorf("engine: load summary: %w", err)
	}
	if sum != nil && strings.TrimSpace(sum.Summary) != "" {
		msgs = append(msgs, storecontract.TimelineMessage{
			Role:    string(llmcontract.RoleAssistant),
			Content: "[Recent timeline summary]\n" + sum.Summary,
		})
	}
	active, err := m.store.ListActiveTimeline(ctx, m.cfg.timelineLimit)
	if err != nil {
		return timelineBuildResult{}, fmt.Errorf("engine: list active timeline: %w", err)
	}
	msgs = append(msgs, active...)
	if len(in.pending) > 0 {
		msgs = append(msgs, storecontract.TimelineMessage{
			Role:      string(llmcontract.RoleUser),
			Content:   formatPendingTodos(time.Now().Format(time.RFC3339), in.pending, in.reminded),
			CreatedAt: time.Now().UTC(),
		})
	}
	return timelineBuildResult{system: system, messages: msgs}, nil
}

// commitThink 在思考成功后依次落盘本次看到的待办视图与助手消息。
//
// 待办视图只作为临时消息交给模型，若不落盘，待办被关闭后其内容只存在于工具结果中；
// 工具结果写入失败或进程中断时，事件内容会从后续上下文中消失。因此这里先把视图写入时间线，
// 与上一次已落盘的视图相同时跳过。视图落盘失败时直接返回，调用方不会执行对应工具。
// 助手内容与工具调用均为空时不写入空助手消息。
func (m *timelineManager) commitThink(ctx context.Context, pending []storecontract.TodoItem, assistant storecontract.TimelineMessage) error {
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
func (m *timelineManager) persistPendingSnapshot(ctx context.Context, pending []storecontract.TodoItem) error {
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
		return fmt.Errorf("engine: persist pending todo snapshot: %w", err)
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

// appendToolResult 按字节上限截断工具输出并写入时间线。
func (m *timelineManager) appendToolResult(ctx context.Context, msg storecontract.TimelineMessage) error {
	if msg.ToolResult != nil {
		tr := *msg.ToolResult
		tr.Content = TruncateUTF8(tr.Content, m.cfg.maxToolOutputBytes)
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

// compact 在活跃时间线超过阈值时反复把最早一半压缩进滚动摘要，直至不超过阈值；失败只记警告日志。
//
// 读取全部未压缩记录而不是最近一段，保证被标记为已压缩的每条记录都进入过摘要，
// 即使待办长期未关闭、压缩被推迟导致时间线积压，也不会丢失未摘要的历史。
func (m *timelineManager) compact(ctx context.Context, model llmcontract.Model) {
	if m.cfg.compactThreshold <= 0 || model == nil {
		return
	}
	for ctx.Err() == nil {
		active, err := m.store.ListActiveTimeline(ctx, 0)
		if err != nil {
			m.logger.Warn("engine: list active timeline for compaction failed", "err", err)
			return
		}
		if len(active) <= m.cfg.compactThreshold {
			return
		}
		cut := len(active) / 2
		if cut <= 0 {
			return
		}
		if !m.compactOlder(ctx, model, active[:cut]) {
			return
		}
	}
}

// compactOlder 用 model 摘要 older 并把其中最晚一条及更早的记录标记为已压缩；失败返回 false。
func (m *timelineManager) compactOlder(ctx context.Context, model llmcontract.Model, older []storecontract.TimelineMessage) bool {
	cutID := older[len(older)-1].ID
	prevSum, _ := m.store.LoadSummary(ctx)
	prompt := buildCompactPrompt(prevSum, older)

	compactCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := model.Generate(compactCtx, llmcontract.ThinkRequest{
		System:    compactSystemPrompt,
		Messages:  []llmcontract.Message{{Role: llmcontract.RoleUser, Content: prompt}},
		MaxTokens: 512,
	})
	if err != nil || resp == nil || strings.TrimSpace(resp.Content) == "" {
		m.logger.Warn("engine: timeline compaction skipped", "err", err)
		return false
	}
	steps := 1
	if prevSum != nil {
		steps += prevSum.StepCount
	}
	summary := TruncateUTF8(strings.TrimSpace(resp.Content), 2048)
	if err := m.store.CompactTimeline(ctx, cutID, storecontract.TimelineSummary{
		Summary:       summary,
		CompactedUpTo: cutID,
		StepCount:     steps,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		m.logger.Warn("engine: persist compacted summary failed", "err", err)
		return false
	}
	m.emitCompact(summary)
	return true
}

// buildCompactPrompt 构造合并旧摘要与待压缩时间线的提示词。
func buildCompactPrompt(prevSum *storecontract.TimelineSummary, older []storecontract.TimelineMessage) string {
	var b strings.Builder
	if prevSum != nil && strings.TrimSpace(prevSum.Summary) != "" {
		b.WriteString("Previous summary:\n")
		b.WriteString(prevSum.Summary)
		b.WriteString("\n\n")
	}
	b.WriteString("Earlier entries to merge:\n")
	for _, msg := range older {
		b.WriteString(msg.Role)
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

// formatPendingTodos 把当前待办队列渲染为供模型本次思考查看的临时消息。
//
// 参数：
//   - nowStr：当前 RFC3339 时间文本。
//   - pending：当前处于 [storecontract.TodoPending] 状态的待办列表。
//   - reminded：可选；命中集合的待办会在头行后附带 [unhandledTodoReminder] 提醒。
func formatPendingTodos(nowStr string, pending []storecontract.TodoItem, reminded map[string]struct{}) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[now: %s]\n[Pending Todos: %d]\n", nowStr, len(pending))
	limit := len(pending)
	if limit > maxPromptTodos {
		limit = maxPromptTodos
	}
	for _, item := range pending[:limit] {
		fmt.Fprintf(&b, "\n[todo id=%s", item.ID)
		if item.Source != "" {
			fmt.Fprintf(&b, " source=%s", item.Source)
		}
		if item.EventName != "" {
			fmt.Fprintf(&b, " event=%s", item.EventName)
		}
		if item.EventID != "" {
			fmt.Fprintf(&b, " event_id=%s", item.EventID)
		}
		b.WriteString("]\n")
		if _, ok := reminded[item.ID]; ok {
			b.WriteString("[提醒] " + unhandledTodoReminder + "（可使用 todo__complete / todo__abandon 清掉，或使用 todo__defer / cron__schedule 挂 cron 延后并清掉当前待办）。\n")
		}
		if title := strings.TrimSpace(item.Title); title != "" {
			b.WriteString(title)
			b.WriteByte('\n')
		}
		if detail := strings.TrimSpace(item.Detail); detail != "" && detail != strings.TrimSpace(item.Title) {
			b.WriteString(TruncateUTF8(detail, maxTodoDetailPromptBytes))
			b.WriteByte('\n')
		}
	}
	if len(pending) > limit {
		fmt.Fprintf(&b, "\n... (%d more pending todos; use todo__list to inspect)\n", len(pending)-limit)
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
