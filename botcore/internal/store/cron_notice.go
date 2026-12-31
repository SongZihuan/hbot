package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// ListUnforwardedCronNotices 返回已触发且尚未标记通知已转发的定时条目。
func (s *Store) ListUnforwardedCronNotices(ctx context.Context) ([]engine.CronEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT seq, id, fire_at, reason, payload, todo_id, status, fired_at, created_at, updated_at
		 FROM cron_jobs
		 WHERE notice_forwarded = 0 AND status = ?
		 ORDER BY seq ASC`,
		string(engine.CronFired),
	)
	if err != nil {
		return nil, fmt.Errorf("store: list unforwarded cron notices: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []engine.CronEntry
	for rows.Next() {
		entry, err := scanCronRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate unforwarded cron notices: %w", err)
	}
	return out, nil
}

// MarkCronNoticeForwarded 标记某定时条目的到点通知已成功转发到自定义待办队列。
func (s *Store) MarkCronNoticeForwarded(ctx context.Context, seq int64) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE cron_jobs SET notice_forwarded = 1 WHERE seq = ?`, seq,
	); err != nil {
		return fmt.Errorf("store: mark cron notice forwarded %d: %w", seq, err)
	}
	return nil
}

// scanCronRow 将查询行解码为 [engine.CronEntry]。
func scanCronRow(sc todoScanner) (engine.CronEntry, error) {
	var entry engine.CronEntry
	var fireStr, payloadStr, statusStr, firedStr, createdStr, updatedStr string
	if err := sc.Scan(
		&entry.Seq, &entry.ID, &fireStr, &entry.Reason, &payloadStr,
		&entry.TodoID, &statusStr, &firedStr, &createdStr, &updatedStr,
	); err != nil {
		return engine.CronEntry{}, fmt.Errorf("store: scan cron row: %w", err)
	}
	entry.FireAt = parseCronTime(fireStr)
	if payloadStr != "" {
		entry.Payload = json.RawMessage(payloadStr)
	}
	entry.Status = engine.CronStatus(statusStr)
	entry.FiredAt = parseCronTime(firedStr)
	entry.CreatedAt = parseCronTime(createdStr)
	entry.UpdatedAt = parseCronTime(updatedStr)
	return entry, nil
}

// legacyClockForwardEndpoint 是旧 clock 已触发事件补投到自定义待办存储后的转发标记所在端点。
const legacyClockForwardEndpoint = "clock.legacy.forwarded"

// ListUnforwardedLegacyClockTodos 返回迁移进 SQLite 待办表、尚未补投到自定义待办存储的旧 clock 待办。
//
// 只返回仍为 pending 的记录：迁移后已在 SQLite 中办结的旧事件不再补投。
func (s *Store) ListUnforwardedLegacyClockTodos(ctx context.Context) ([]engine.TodoItem, error) {
	items, err := s.ListTodos(ctx, engine.TodoPending)
	if err != nil {
		return nil, err
	}
	var out []engine.TodoItem
	for _, item := range items {
		if item.Source != "clock" || item.EventID == "" {
			continue
		}
		mark, err := s.GetEventCursor(ctx, legacyClockForwardEndpoint, item.EventID)
		if err != nil {
			return nil, err
		}
		if mark != "" {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

// MarkLegacyClockTodoForwarded 标记某条旧 clock 待办已成功补投到自定义待办存储。
func (s *Store) MarkLegacyClockTodoForwarded(ctx context.Context, eventID string) error {
	return s.SaveEventCursor(ctx, engine.CursorRecord{
		EndpointID: legacyClockForwardEndpoint,
		EventName:  eventID,
		Cursor:     "1",
		UpdatedAt:  time.Now().UTC(),
	})
}
