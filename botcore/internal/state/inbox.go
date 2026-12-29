package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// EnqueueInbox 原子写入 Inbox；重复 event_id 会被忽略，但仍推进 cursor。
//
// 返回值：
//   - 第二个返回值 == true：这是新事件。
//   - 第二个返回值 == false：重复 event_id 被忽略。
func (s *SQLiteStore) EnqueueInbox(ctx context.Context, ev engine.InboxRecord) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("state: begin inbox tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	status := ev.Status
	if status == "" {
		status = engine.InboxUnread
	}
	eventTime := ev.Timestamp
	if eventTime.IsZero() {
		eventTime = time.Now().UTC()
	}
	receivedAt := ev.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now().UTC()
	}
	var rawData string
	if len(ev.RawData) > 0 {
		rawData = string(ev.RawData)
	}

	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO inbox
		 (endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.EndpointID, ev.EventID, ev.EventName, ev.Cursor, ev.Text, rawData,
		string(status), ev.Policy, ev.Attempts, ev.LastError,
		eventTime.UTC().Format(time.RFC3339Nano), receivedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, false, fmt.Errorf("state: insert inbox: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("state: inbox rows affected: %w", err)
	}

	if ev.Cursor != "" && ev.EventName != "" {
		if err := upsertCursorTx(ctx, tx, engine.CursorRecord{
			EndpointID: ev.EndpointID,
			EventName:  ev.EventName,
			Cursor:     ev.Cursor,
			UpdatedAt:  receivedAt,
		}); err != nil {
			return 0, false, err
		}
	}

	if affected == 0 {
		if err := tx.Commit(); err != nil {
			return 0, false, fmt.Errorf("state: commit dedup inbox tx: %w", err)
		}
		return 0, false, nil
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("state: inbox last insert id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("state: commit inbox tx: %w", err)
	}
	return id, true, nil
}

// ListInbox 按状态列出 Inbox 事件。
func (s *SQLiteStore) ListInbox(ctx context.Context, status engine.InboxStatus, limit int) ([]engine.InboxRecord, error) {
	query, args := inboxListQuery(status, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("state: list inbox: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []engine.InboxRecord
	for rows.Next() {
		var ev engine.InboxRecord
		var rawData, statusStr, eventTimeStr, receivedStr string
		if err := rows.Scan(
			&ev.ID, &ev.EndpointID, &ev.EventID, &ev.EventName, &ev.Cursor,
			&ev.Text, &rawData, &statusStr, &ev.Policy, &ev.Attempts,
			&ev.LastError, &eventTimeStr, &receivedStr,
		); err != nil {
			return nil, fmt.Errorf("state: scan inbox: %w", err)
		}
		ev.Status = engine.InboxStatus(statusStr)
		if rawData != "" {
			ev.RawData = json.RawMessage(rawData)
		}
		if t, err := time.Parse(time.RFC3339Nano, eventTimeStr); err == nil {
			ev.Timestamp = t
		}
		if t, err := time.Parse(time.RFC3339Nano, receivedStr); err == nil {
			ev.ReceivedAt = t
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: iterate inbox: %w", err)
	}
	return out, nil
}

// inboxListQuery 按状态与条数上限生成 Inbox 查询语句。
func inboxListQuery(status engine.InboxStatus, limit int) (string, []any) {
	const cols = `SELECT id, endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at FROM inbox`
	switch {
	case status == "" && limit > 0:
		return cols + ` ORDER BY id ASC LIMIT ?`, []any{limit}
	case status == "":
		return cols + ` ORDER BY id ASC`, nil
	case limit > 0:
		return cols + ` WHERE status = ? ORDER BY id ASC LIMIT ?`, []any{string(status), limit}
	default:
		return cols + ` WHERE status = ? ORDER BY id ASC`, []any{string(status)}
	}
}

// MarkInboxRead 把指定 Inbox 事件标为已读。
func (s *SQLiteStore) MarkInboxRead(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("state: begin mark read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE inbox SET status = ? WHERE id = ?`, string(engine.InboxRead), id,
		); err != nil {
			return fmt.Errorf("state: mark inbox read %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("state: commit mark read tx: %w", err)
	}
	return nil
}

// RecordInboxFailure 增加失败次数，达到上限后转为 dead，且不改已读事件。
func (s *SQLiteStore) RecordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("state: begin failure tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, id := range ids {
		var attempts int
		err := tx.QueryRowContext(ctx, `SELECT attempts FROM inbox WHERE id = ?`, id).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("state: read inbox attempts %d: %w", id, err)
		}
		attempts++
		nextStatus := engine.InboxUnread
		if maxAttempts > 0 && attempts >= maxAttempts {
			nextStatus = engine.InboxDead
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE inbox SET attempts = ?, last_error = ?, status = ? WHERE id = ? AND status != ?`,
			attempts, errMsg, string(nextStatus), id, string(engine.InboxRead),
		); err != nil {
			return fmt.Errorf("state: update inbox failure %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("state: commit failure tx: %w", err)
	}
	return nil
}
