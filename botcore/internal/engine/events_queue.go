package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

// emitTodo 记录待办进入或离开队列。
func (e *Engine) emitTodo(event string, item TodoItem) {
	attrs := []slog.Attr{
		e.roundAttr(),
		slog.String(fieldTodoID, item.ID),
		slog.String(fieldStatus, string(item.Status)),
		slog.String(fieldContent, item.Title),
	}
	if item.Source != "" {
		attrs = append(attrs, slog.String(fieldSource, item.Source))
	}
	if sender := todoSender(item); sender != "" {
		attrs = append(attrs, slog.String(fieldSender, sender))
	}
	e.emit(event, attrs...)
}

// todoSender 从待办详情 JSON 提取发送人，供 todo_in 区分渠道入口。
func todoSender(item TodoItem) string {
	detail := strings.TrimSpace(item.Detail)
	if detail == "" || detail[0] != '{' {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(detail), &payload) != nil {
		return ""
	}
	for _, key := range []string{"from_nick", "from_username", "from_user_id"} {
		if s := stringifySender(payload[key]); s != "" {
			return s
		}
	}
	return ""
}

// stringifySender 把 JSON 里的发送人字段收成日志可用的短文本。
func stringifySender(v any) string {
	switch n := v.(type) {
	case string:
		return strings.TrimSpace(n)
	case float64:
		b, _ := json.Marshal(n)
		return string(b)
	default:
		return ""
	}
}

// loadPending 读取当前 pending 待办，并把尚未记录过的条目写成 todo_in。
func (e *Engine) loadPending(ctx context.Context) ([]TodoItem, error) {
	pending, err := e.todo.listPending(ctx)
	if err != nil {
		return nil, err
	}
	e.notePendingTodos(pending)
	return pending, nil
}

// notePendingTodos 把尚未记录过的 pending 待办写成 todo_in。
func (e *Engine) notePendingTodos(items []TodoItem) {
	if e == nil {
		return
	}
	e.todoSeenMu.Lock()
	defer e.todoSeenMu.Unlock()
	if e.todoSeen == nil {
		e.todoSeen = make(map[string]struct{})
	}
	for _, item := range items {
		if item.ID == "" {
			continue
		}
		if _, ok := e.todoSeen[item.ID]; ok {
			continue
		}
		e.todoSeen[item.ID] = struct{}{}
		e.emitTodo(eventTodoIn, item)
	}
}

// emitCron 记录 cron 安排或触发。
func (e *Engine) emitCron(event string, entry CronEntry) {
	e.emit(event,
		e.roundAttr(),
		slog.String(fieldCronID, entry.ID),
		slog.String(fieldTodoID, entry.TodoID),
		slog.String(fieldStatus, string(entry.Status)),
		slog.String(fieldFireAt, entry.FireAt.UTC().Format(time.RFC3339Nano)),
		slog.String(fieldContent, entry.Reason),
	)
}

// noteSchedule 记录一次成功的 cron 安排。
func (m *cronManager) noteSchedule(entry CronEntry) {
	if m == nil || m.engine == nil {
		return
	}
	m.engine.emitCron(eventCronSchedule, entry)
}

// noteFired 记录到点触发，并把因此新入队的待办记为 todo_in。
func (m *cronManager) noteFired(ctx context.Context, fired []CronEntry) {
	if m == nil || m.engine == nil {
		return
	}
	for _, entry := range fired {
		m.engine.emitCron(eventCronFire, entry)
	}
	pending, err := m.engine.todo.listPending(ctx)
	if err != nil {
		return
	}
	m.engine.notePendingTodos(pending)
}

// emitUrgent 记录突发打断及因此跳过的工具调用编号。
func (e *Engine) emitUrgent(skipped []string) {
	if skipped == nil {
		skipped = []string{}
	}
	e.emit(eventUrgentInterrupt,
		e.roundAttr(),
		slog.Any(fieldSkipped, skipped),
	)
}

// emitJob 记录后台任务状态变化。
func (e *Engine) emitJob(job Job) {
	e.emit(eventJobStatus,
		e.roundAttr(),
		slog.String(fieldJobID, job.ID),
		slog.String(fieldToolCallID, job.ToolCallID),
		slog.String(fieldToolName, job.ToolName),
		slog.String(fieldStatus, string(job.Status)),
	)
}

// noteJobs 把一组后台任务状态写入事件日志。
func (m *jobManager) noteJobs(jobs []Job) {
	if m == nil || m.engine == nil {
		return
	}
	for _, job := range jobs {
		m.engine.emitJob(job)
	}
}

// noteJobFinished 记录后台任务终态，并把因此新入队的待办记为 todo_in。
func (m *jobManager) noteJobFinished(job Job) {
	if m == nil || m.engine == nil {
		return
	}
	m.engine.emitJob(job)
	pending, err := m.engine.todo.listPending(context.Background())
	if err != nil {
		return
	}
	m.engine.notePendingTodos(pending)
}
