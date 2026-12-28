package core

import (
	"fmt"
	"sort"
	"strings"
)

// kernelProtocolPrompt 是内核协议提示，约束模型必须用工具对外行动并显式确认 Inbox。
const kernelProtocolPrompt = `You are a single continuously running digital employee.
- User messages are external event observations, not traditional chat turns.
- Your plain text output is internal reasoning/notes for yourself and will NOT be sent externally; use tools to reply, record tasks, or take any external action.
- Every delivered inbox event has a numeric inbox_id. You MUST call inbox__mark_read with its inbox_id once handled (or transferred to your workboard/clock) before sleeping.
- When no further actions remain for this wake cycle, stop calling tools to return to sleep.`

// buildSystemPrompt 拼接内核协议、用户系统提示与 before_system Hook 输出。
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

// buildWakeVars 构造 before_wake Hook 可用的模板变量。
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

// formatWakeMessage 把本轮事件格式化为模型可见的唤醒用户消息。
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

// summarizeBatchActivity 生成当前活动摘要，供分流器判断是否打断。
func summarizeBatchActivity(batch []InboxEvent) string {
	if len(batch) == 0 {
		return ""
	}
	ev := batch[len(batch)-1]
	return fmt.Sprintf("handling %d event(s), latest=%s/%s: %s", len(batch), ev.EndpointID, ev.EventName, TruncateUTF8(ev.Text, 120))
}

// sortedIDs 把未读事件 ID 排成稳定顺序，便于门禁提示与失败记账。
func sortedIDs(m map[int64]InboxEvent) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// sanitizeTimelineMessages 修复时间线中 assistant(tool_calls) 与 tool 的邻接关系。
//
// 窗口截断、中途崩溃或消息交错都可能破坏这种邻接；修复后模型才能继续工具循环。
func sanitizeTimelineMessages(msgs []Message) []Message {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]Message, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == RoleTool {
			// 没有前置匹配 assistant(tool_calls) 的孤立 tool 消息。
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

// repairAssistantToolBlock 修复单个助手工具块的回复邻接关系。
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

// collectMatchedTool 收集与当前助手 tool_calls 匹配的 tool 回复。
func collectMatchedTool(next Message, expected map[string]struct{}, matched map[string]Message) {
	if next.ToolResult == nil {
		return
	}
	if _, ok := expected[next.ToolResult.ToolCallID]; ok {
		matched[next.ToolResult.ToolCallID] = next
	}
}

// orderedToolReplies 按 tool_calls 顺序重排回复，缺失时补中断占位。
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
