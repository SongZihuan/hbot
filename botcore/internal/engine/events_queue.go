package engine

import (
	"context"
	"log/slog"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// emitTodo 记录待办进入或离开队列。
func (e *Engine) emitTodo(event string, item storecontract.TodoItem) {
	e.emit(event,
		e.roundAttr(),
		slog.String(fieldTodoID, item.ID),
		slog.String(fieldStatus, string(item.Status)),
		slog.String(fieldContent, item.Title),
	)
}

// loadPending 读取当前 pending 待办，并把尚未记录过的条目写成 todo_in。
func (e *Engine) loadPending(ctx context.Context) ([]storecontract.TodoItem, error) {
	pending, err := e.todo.listPending(ctx)
	if err != nil {
		return nil, err
	}
	e.notePendingTodos(pending)
	return pending, nil
}

// notePendingTodos 把尚未记录过的 pending 待办写成 todo_in。
func (e *Engine) notePendingTodos(items []storecontract.TodoItem) {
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
func (e *Engine) emitCron(event string, entry storecontract.CronEntry) {
	e.emit(event,
		e.roundAttr(),
		slog.String(fieldCronID, entry.ID),
		slog.String(fieldTodoID, entry.TodoID),
		slog.String(fieldStatus, string(entry.Status)),
		slog.String(fieldFireAt, entry.FireAt.UTC().Format(time.RFC3339Nano)),
		slog.String(fieldContent, entry.Reason),
	)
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
func (e *Engine) emitJob(job storecontract.Job) {
	e.emit(eventJobStatus,
		e.roundAttr(),
		slog.String(fieldJobID, job.ID),
		slog.String(fieldToolCallID, job.ToolCallID),
		slog.String(fieldToolName, job.ToolName),
		slog.String(fieldStatus, string(job.Status)),
	)
}

