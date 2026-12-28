package core

import (
	"fmt"
	"sort"
	"strings"
)

const kernelProtocolPrompt = `You are a single continuously running digital employee.
- User messages are external event observations, not traditional chat turns.
- Your plain text output is internal reasoning/notes for yourself and will NOT be sent externally; use tools to reply, record tasks, or take any external action.
- Every delivered inbox event has a numeric inbox_id. You MUST call inbox__mark_read with its inbox_id once handled (or transferred to your workboard/clock) before sleeping.
- When no further actions remain for this wake cycle, stop calling tools to return to sleep.`

func buildSystemPrompt(userPrompt, beforeSystemText string) string {
	var parts []string
	parts = append(parts, kernelProtocolPrompt)
	if u := strings.TrimSpace(userPrompt); u != "" {
		parts = append(parts, u)
	}
	if bs := strings.TrimSpace(beforeSystemText); bs != "" {
		parts = append(parts, bs)
	}
	return strings.Join(parts, "\n\n---\n\n")
}

func buildWakeVars(nowStr, botID string, batch []InboxEvent) map[string]any {
	var texts []string
	last := InboxEvent{}
	for _, ev := range batch {
		if ev.Text != "" {
			texts = append(texts, ev.Text)
		}
		last = ev
	}
	raw := ""
	if len(last.RawData) > 0 {
		raw = string(last.RawData)
	}
	return map[string]any{
		"now":          nowStr,
		"bot":          map[string]any{"id": botID},
		"events_count": len(batch),
		"event": map[string]any{
			"id":       last.EventID,
			"inbox_id": last.ID,
			"endpoint": last.EndpointID,
			"name":     last.EventName,
			"text":     strings.Join(texts, "\n"),
			"raw":      raw,
		},
	}
}

func formatWakeMessage(nowStr, beforeWakeText string, batch []InboxEvent) string {
	var b strings.Builder
	b.WriteString("[now: ")
	b.WriteString(nowStr)
	b.WriteString("]\n")
	if strings.TrimSpace(beforeWakeText) != "" {
		b.WriteString("\n")
		b.WriteString(strings.TrimSpace(beforeWakeText))
		b.WriteString("\n")
	}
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

func summarizeBatchActivity(batch []InboxEvent) string {
	if len(batch) == 0 {
		return ""
	}
	ev := batch[len(batch)-1]
	return fmt.Sprintf("handling %d event(s), latest=%s/%s: %s", len(batch), ev.EndpointID, ev.EventName, TruncateUTF8(ev.Text, 120))
}

func sortedIDs(m map[int64]InboxEvent) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// sanitizeTimelineMessages 修复因窗口截断、中途崩溃或消息交错导致的
// assistant(tool_calls) 与 tool 邻接关系损坏。
func sanitizeTimelineMessages(msgs []Message) []Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == RoleTool {
			// Orphan tool message with no preceding matching assistant(tool_calls).
			continue
		}
		if m.Role != RoleAssistant || len(m.ToolCalls) == 0 {
			out = append(out, m)
			continue
		}
		repaired, next := repairAssistantToolBlock(msgs, i)
		out = append(out, repaired...)
		i = next
	}
	return out
}

func repairAssistantToolBlock(msgs []Message, i int) ([]Message, int) {
	m := msgs[i]
	expected := make(map[string]struct{}, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		expected[tc.ID] = struct{}{}
	}
	matched := make(map[string]Message, len(m.ToolCalls))
	var interleaved []Message

	j := i + 1
	for ; j < len(msgs); j++ {
		next := msgs[j]
		if next.Role == RoleAssistant {
			break
		}
		if next.Role == RoleTool {
			collectMatchedTool(next, expected, matched)
			continue
		}
		interleaved = append(interleaved, next)
	}

	out := []Message{m}
	out = append(out, orderedToolReplies(m.ToolCalls, matched)...)
	out = append(out, interleaved...)
	return out, j - 1
}

func collectMatchedTool(next Message, expected map[string]struct{}, matched map[string]Message) {
	if next.ToolResult == nil {
		return
	}
	if _, ok := expected[next.ToolResult.ToolCallID]; ok {
		matched[next.ToolResult.ToolCallID] = next
	}
}

func orderedToolReplies(calls []ToolCall, matched map[string]Message) []Message {
	out := make([]Message, 0, len(calls))
	for _, tc := range calls {
		if tm, ok := matched[tc.ID]; ok {
			out = append(out, tm)
			continue
		}
		out = append(out, Message{
			Role: RoleTool,
			ToolResult: &ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    "[tool call interrupted before completion]",
				IsError:    true,
			},
		})
	}
	return out
}
