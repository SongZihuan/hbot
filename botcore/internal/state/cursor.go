package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	_ "modernc.org/sqlite"
)

// GetEventCursor 读取指定端点事件流已保存的 cursor。
//
// 返回值：
//   - 已有记录：返回保存的 cursor。
//   - 没有记录：返回空字符串，而不是错误。
func (s *SQLiteStore) GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error) {
	var cursor string
	err := s.db.QueryRowContext(ctx,
		`SELECT cursor FROM event_cursors WHERE endpoint_id = ? AND event_name = ?`,
		endpointID, eventName,
	).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("state: get cursor: %w", err)
	}
	return cursor, nil
}

// SaveEventCursor 保存指定端点事件流的最新 cursor。
func (s *SQLiteStore) SaveEventCursor(ctx context.Context, cursor core.EventCursor) error {
	return upsertCursorExec(ctx, s.db, cursor)
}

// upsertCursorTx 在事务中写入或更新事件 cursor。
func upsertCursorTx(ctx context.Context, tx *sql.Tx, cursor core.EventCursor) error {
	ts := cursor.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO event_cursors (endpoint_id, event_name, cursor, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(endpoint_id, event_name) DO UPDATE SET
			cursor=excluded.cursor,
			updated_at=excluded.updated_at`,
		cursor.EndpointID, cursor.EventName, cursor.Cursor, ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("state: save cursor: %w", err)
	}
	return nil
}

// upsertCursorExec 在非事务连接上写入或更新事件 cursor。
func upsertCursorExec(ctx context.Context, db *sql.DB, cursor core.EventCursor) error {
	ts := cursor.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := db.ExecContext(ctx,
		`INSERT INTO event_cursors (endpoint_id, event_name, cursor, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(endpoint_id, event_name) DO UPDATE SET
			cursor=excluded.cursor,
			updated_at=excluded.updated_at`,
		cursor.EndpointID, cursor.EventName, cursor.Cursor, ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("state: save cursor: %w", err)
	}
	return nil
}
