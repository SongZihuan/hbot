package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// AppendTimeline 追加一条时间线记录并返回自增 ID。
func (s *Store) AppendTimeline(ctx context.Context, msg storecontract.TimelineMessage) (int64, error) {
	var tcJSON, trJSON []byte
	var err error
	if len(msg.ToolCalls) > 0 {
		tcJSON, err = json.Marshal(msg.ToolCalls)
		if err != nil {
			return 0, fmt.Errorf("store: marshal tool_calls: %w", err)
		}
	}
	if msg.ToolResult != nil {
		trJSON, err = json.Marshal(msg.ToolResult)
		if err != nil {
			return 0, fmt.Errorf("store: marshal tool_result: %w", err)
		}
	}
	ts := msg.CreatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO timeline (role, content, tool_calls_json, tool_result_json, compacted, created_at)
		 VALUES (?, ?, ?, ?, 0, ?)`,
		msg.Role, msg.Content, string(tcJSON), string(trJSON), ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, fmt.Errorf("store: append timeline: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: timeline last insert id: %w", err)
	}
	return id, nil
}

// ListActiveTimeline 返回尚未压缩的时间线记录。
func (s *Store) ListActiveTimeline(ctx context.Context, limit int) ([]storecontract.TimelineMessage, error) {
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, role, content, tool_calls_json, tool_result_json, created_at FROM (
				SELECT id, role, content, tool_calls_json, tool_result_json, created_at
				FROM timeline WHERE compacted = 0 ORDER BY id DESC LIMIT ?
			) ORDER BY id ASC`,
			limit,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, role, content, tool_calls_json, tool_result_json, created_at
			 FROM timeline WHERE compacted = 0 ORDER BY id ASC`,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list active timeline: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []storecontract.TimelineMessage
	for rows.Next() {
		var id int64
		var role, content, tcJSON, trJSON, createdStr string
		if err := rows.Scan(&id, &role, &content, &tcJSON, &trJSON, &createdStr); err != nil {
			return nil, fmt.Errorf("store: scan timeline: %w", err)
		}
		m := storecontract.TimelineMessage{ID: id, Role: role, Content: content}
		if tcJSON != "" {
			if err := json.Unmarshal([]byte(tcJSON), &m.ToolCalls); err != nil {
				return nil, fmt.Errorf("store: unmarshal tool_calls: %w", err)
			}
		}
		if trJSON != "" {
			var tr storecontract.TimelineToolResult
			if err := json.Unmarshal([]byte(trJSON), &tr); err != nil {
				return nil, fmt.Errorf("store: unmarshal tool_result: %w", err)
			}
			m.ToolResult = &tr
		}
		if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
			m.CreatedAt = t
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate timeline: %w", err)
	}
	return out, nil
}

// CompactTimeline 标记已压缩记录并写入滚动摘要。
func (s *Store) CompactTimeline(ctx context.Context, upToID int64, summary storecontract.TimelineSummary) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin compact tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if upToID > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE timeline SET compacted = 1 WHERE id <= ? AND compacted = 0`, upToID,
		); err != nil {
			return fmt.Errorf("store: mark timeline compacted: %w", err)
		}
	}
	ts := summary.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO timeline_summary (id, summary, compacted_up_to, step_count, updated_at)
		 VALUES (1, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			summary=excluded.summary,
			compacted_up_to=excluded.compacted_up_to,
			step_count=excluded.step_count,
			updated_at=excluded.updated_at`,
		summary.Summary, summary.CompactedUpTo, summary.StepCount, ts.UTC().Format(time.RFC3339Nano),
	); err != nil {
		return fmt.Errorf("store: upsert summary: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit compact tx: %w", err)
	}
	return nil
}

// LoadSummary 读取滚动摘要。
//
// 返回值：
//   - 已有摘要：返回摘要对象。
//   - 尚无摘要：返回 nil, nil。
func (s *Store) LoadSummary(ctx context.Context) (*storecontract.TimelineSummary, error) {
	var sum storecontract.TimelineSummary
	var updatedStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT summary, compacted_up_to, step_count, updated_at FROM timeline_summary WHERE id = 1`,
	).Scan(&sum.Summary, &sum.CompactedUpTo, &sum.StepCount, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: load summary: %w", err)
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		sum.UpdatedAt = t
	}
	return &sum, nil
}
