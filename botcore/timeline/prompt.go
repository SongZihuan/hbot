package timeline

import (
	"fmt"
	"strings"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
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
	if limit > MaxPromptTodos {
		limit = MaxPromptTodos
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
			b.WriteString(truncateUTF8(detail, maxTodoDetailPromptBytes))
			b.WriteByte('\n')
		}
	}
	if len(pending) > limit {
		fmt.Fprintf(&b, "\n... (%d more pending todos; use todo__list to inspect)\n", len(pending)-limit)
	}
	return strings.TrimSpace(b.String())
}
