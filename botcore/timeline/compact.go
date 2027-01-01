package timeline

import (
	"context"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// compactSystemPrompt 是滚动压缩摘要的系统提示。
const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve unresolved tasks, IDs (chat_id, run_id, task_id, todo_id, event_id), decisions, key facts, and lessons learned.
Respond concisely with plain text only.`

// Compact 在活跃时间线超过阈值时反复把最早一半压缩进滚动摘要，直至不超过阈值；失败只记警告日志。
//
// 读取全部未压缩记录而不是最近一段，保证被标记为已压缩的每条记录都进入过摘要，
// 即使待办长期未关闭、压缩被推迟导致时间线积压，也不会丢失未摘要的历史。
// 返回本次成功写入的摘要列表，供上层记录运行事件。
func (m *Manager) Compact(ctx context.Context, model llmcontract.Model) []string {
	if m.cfg.CompactThreshold <= 0 || model == nil {
		return nil
	}
	var summaries []string
	for ctx.Err() == nil {
		active, err := m.store.ListActiveTimeline(ctx, 0)
		if err != nil {
			m.logger.Warn("timeline: list active timeline for compaction failed", "err", err)
			return summaries
		}
		if len(active) <= m.cfg.CompactThreshold {
			return summaries
		}
		cut := len(active) / 2
		if cut <= 0 {
			return summaries
		}
		summary, ok := m.compactOlder(ctx, model, active[:cut])
		if !ok {
			return summaries
		}
		summaries = append(summaries, summary)
	}
	return summaries
}

// compactOlder 用 model 摘要 older 并把其中最晚一条及更早的记录标记为已压缩；失败返回 ("", false)。
func (m *Manager) compactOlder(ctx context.Context, model llmcontract.Model, older []storecontract.TimelineMessage) (string, bool) {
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
		m.logger.Warn("timeline: compaction skipped", "err", err)
		return "", false
	}
	steps := 1
	if prevSum != nil {
		steps += prevSum.StepCount
	}
	summary := truncateUTF8(strings.TrimSpace(resp.Content), 2048)
	if err := m.store.CompactTimeline(ctx, cutID, storecontract.TimelineSummary{
		Summary:       summary,
		CompactedUpTo: cutID,
		StepCount:     steps,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		m.logger.Warn("timeline: persist compacted summary failed", "err", err)
		return "", false
	}
	return summary, true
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
			b.WriteString(truncateUTF8(msg.ToolResult.Content, 300))
		} else {
			b.WriteString(truncateUTF8(msg.Content, 400))
		}
		b.WriteByte('\n')
	}
	return b.String()
}
