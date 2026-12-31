package store

import (
	"context"
	"encoding/json"
	"fmt"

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
