package core

import (
	"context"
	"strings"
	"time"
)

const compactSystemPrompt = `Summarize the following earlier timeline entries of a single-mind digital employee.
Preserve all unresolved task references, IDs (chat_id, run_id, task_id, event_id), decisions, key facts, and lessons learned.
Respond concisely with plain text only.`

func (e *Engine) maybeCompactTimeline(ctx context.Context, prevSum *TimelineSummary, steps int, _ string) {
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

func (e *Engine) appendTimeline(ctx context.Context, msg Message) (int64, error) {
	if e.memory != nil {
		return e.memory.AppendTimeline(ctx, msg)
	}
	e.mu.Lock()
	e.memNextID++
	msg.ID = e.memNextID
	e.memTimeline = append(e.memTimeline, msg)
	e.mu.Unlock()
	return msg.ID, nil
}

func (e *Engine) listActiveTimeline(ctx context.Context, limit int) ([]Message, error) {
	if e.memory != nil {
		return e.memory.ListActiveTimeline(ctx, limit)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	msgs := e.memTimeline
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]Message, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (e *Engine) compactTimeline(ctx context.Context, upToID int64, sum TimelineSummary) error {
	if e.memory != nil {
		return e.memory.CompactTimeline(ctx, upToID, sum)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	kept := make([]Message, 0, len(e.memTimeline))
	for _, m := range e.memTimeline {
		if m.ID > upToID {
			kept = append(kept, m)
		}
	}
	e.memTimeline = kept
	copySum := sum
	e.memSummary = &copySum
	return nil
}

func (e *Engine) loadSummary(ctx context.Context) (*TimelineSummary, error) {
	if e.memory != nil {
		return e.memory.LoadSummary(ctx)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.memSummary == nil {
		return nil, nil
	}
	copySum := *e.memSummary
	return &copySum, nil
}
