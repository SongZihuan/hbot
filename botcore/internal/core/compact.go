package core

import (
	"context"
	"strings"
	"time"
)

// compactSystemPrompt 是 Timeline 压缩专用系统提示，要求保留未完成任务与关键 ID。
const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve all unresolved task references, IDs (chat_id, run_id, task_id, event_id), decisions, key facts, and lessons learned.
Respond concisely with plain text only.`

// maybeCompactTimeline 在休眠获批后按阈值压缩较早时间线，失败只记日志不阻断休眠。
//
// 参数：
//   - prevSum：压缩前已有的滚动摘要；没有摘要时为 nil。
//   - steps：本轮唤醒周期实际执行的推理步数。
func (e *Engine) maybeCompactTimeline(ctx context.Context, prevSum *TimelineSummary, steps int) {
	if e.cfg.CompactThreshold <= 0 {
		return
	}
	active, err := e.listActiveTimeline(ctx, e.cfg.CompactThreshold+1)
	if err != nil || len(active) <= e.cfg.CompactThreshold {
		return
	}
	cut := len(active) / 2
	if cut <= 0 {
		return
	}
	older := active[:cut]
	cutID := older[len(older)-1].ID

	var b strings.Builder
	if prevSum != nil && strings.TrimSpace(prevSum.Summary) != "" {
		b.WriteString("Previous summary:\n")
		b.WriteString(prevSum.Summary)
		b.WriteString("\n\n")
	}
	b.WriteString("Earlier entries to merge:\n")
	for _, m := range older {
		b.WriteString(string(m.Role))
		b.WriteString(": ")
		if m.ToolResult != nil {
			b.WriteString(m.ToolResult.Name)
			b.WriteString(" => ")
			b.WriteString(TruncateUTF8(m.ToolResult.Content, 300))
		} else {
			b.WriteString(TruncateUTF8(m.Content, 400))
		}
		b.WriteByte('\n')
	}

	compactCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := e.model.Generate(compactCtx, ModelRequest{
		System:    compactSystemPrompt,
		Messages:  []Message{{Role: RoleUser, Content: b.String()}},
		MaxTokens: 512,
	})
	if err != nil || strings.TrimSpace(resp.Content) == "" {
		e.logger.Warn("core: timeline compaction skipped", "err", err)
		return
	}
	totalSteps := steps
	if prevSum != nil {
		totalSteps += prevSum.StepCount
	}
	if err := e.compactTimeline(ctx, cutID, TimelineSummary{
		Summary:       TruncateUTF8(strings.TrimSpace(resp.Content), 2048),
		CompactedUpTo: cutID,
		StepCount:     totalSteps,
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		e.logger.Warn("core: persist compacted timeline failed", "err", err)
	}
}

// appendTimeline 把一条消息写入 StateStore 时间线，供后续轮次组装上下文。
func (e *Engine) appendTimeline(ctx context.Context, msg Message) (int64, error) {
	return e.state.AppendTimeline(ctx, msg)
}

// listActiveTimeline 读取尚未压缩的活跃时间线，供本轮提示词拼接。
func (e *Engine) listActiveTimeline(ctx context.Context, limit int) ([]Message, error) {
	return e.state.ListActiveTimeline(ctx, limit)
}

// compactTimeline 把指定 ID 及之前的时间线条目标记为已压缩并保存摘要。
func (e *Engine) compactTimeline(ctx context.Context, upToID int64, sum TimelineSummary) error {
	return e.state.CompactTimeline(ctx, upToID, sum)
}

// loadSummary 读取滚动摘要。
//
// 返回值：
//   - 已有摘要：返回摘要对象。
//   - 尚无摘要：返回 nil，而不是空对象。
func (e *Engine) loadSummary(ctx context.Context) (*TimelineSummary, error) {
	return e.state.LoadSummary(ctx)
}
