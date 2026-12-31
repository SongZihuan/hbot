package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// legacyTodoFile 是旧版 todo.json / workboard.json 的反序列化结构。
type legacyTodoFile struct {
	// NextSeq 是旧版自增序号（迁移时保留记录本身即可）。
	NextSeq int64 `json:"next_seq"`
	// Items 按任务 ID 存储旧版任务卡片。
	Items map[string]legacyTodoItem `json:"items"`
}

// legacyTodoItem 描述旧版 todo.json / workboard.json 中的单条任务。
type legacyTodoItem struct {
	// ID 是旧版任务标识。
	ID string `json:"id"`
	// Title 是任务标题。
	Title string `json:"title"`
	// Status 是旧版状态（doing、waiting、blocked、done 等）。
	Status string `json:"status"`
	// WaitingFor 是旧版等待条件。
	WaitingFor string `json:"waiting_for,omitempty"`
	// NotifyTarget 是旧版通知目标。
	NotifyTarget string `json:"notify_target,omitempty"`
	// Notes 是旧版备注。
	Notes string `json:"notes,omitempty"`
	// CreatedAt 是创建时间。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// legacyInboxRow 暂存从旧 inbox 表读出的单行记录，避免查询迭代期间在同一事务上写表。
type legacyInboxRow struct {
	id         int64
	endpointID string
	eventID    string
	eventName  string
	text       string
	rawData    string
	status     string
	lastError  string
	eventTime  string
	receivedAt string
}

// migrateLegacyTx 在建表事务内把旧版 inbox 表与 todo.json / workboard.json 幂等迁入 todos 表。
//
// 旧表与旧文件均保留作为备份；迁移成功后 schema user_version 升至 v4，后续重开不会重复导入。
func (s *Store) migrateLegacyTx(ctx context.Context, tx *sql.Tx) error {
	if err := migrateLegacyInboxTx(ctx, tx); err != nil {
		return err
	}
	return s.migrateLegacyTodoFileTx(ctx, tx)
}

// migrateLegacyInboxTx 若旧 inbox 表存在，则按 id 升序全量迁入 todos 表并保留去重键。
func migrateLegacyInboxTx(ctx context.Context, tx *sql.Tx) error {
	var tableName string
	err := tx.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='inbox'`,
	).Scan(&tableName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: check legacy inbox table: %w", err)
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT id, endpoint_id, event_id, event_name, text, raw_data, status, last_error, event_time, received_at
		 FROM inbox ORDER BY id ASC`,
	)
	if err != nil {
		return fmt.Errorf("store: query legacy inbox: %w", err)
	}
	var pending []legacyInboxRow
	for rows.Next() {
		var r legacyInboxRow
		if err := rows.Scan(
			&r.id, &r.endpointID, &r.eventID, &r.eventName,
			&r.text, &r.rawData, &r.status, &r.lastError,
			&r.eventTime, &r.receivedAt,
		); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: scan legacy inbox: %w", err)
		}
		pending = append(pending, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("store: iterate legacy inbox: %w", err)
	}
	_ = rows.Close()

	for _, r := range pending {
		title, detail := observationTitleAndDetail(engine.Observation{
			EventName: r.eventName,
			Text:      r.text,
			RawData:   json.RawMessage(r.rawData),
		})
		status, resolution := mapLegacyInboxStatus(r.status, r.lastError)
		createdAt := normalizeTimeString(r.receivedAt, r.eventTime)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO todos
			 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			fmt.Sprintf("I%d", r.id), title, detail, r.endpointID, r.eventName, r.eventID,
			string(status), resolution, createdAt, createdAt,
		); err != nil {
			return fmt.Errorf("store: migrate inbox row %d: %w", r.id, err)
		}
	}
	return nil
}

// migrateLegacyTodoFileTx 读取旧 todo.json（不存在时回退 workboard.json）并迁入 todos 表。
func (s *Store) migrateLegacyTodoFileTx(ctx context.Context, tx *sql.Tx) error {
	path := filepath.Join(s.dataDir, "todo.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		path = filepath.Join(s.dataDir, "workboard.json")
		data, err = os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("store: read legacy todo file %s: %w", filepath.Base(path), err)
	}

	var st legacyTodoFile
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("store: decode legacy todo file %s: %w", filepath.Base(path), err)
	}
	items := sortedLegacyTodoItems(st.Items)
	now := time.Now().UTC()
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		title := strings.TrimSpace(it.Title)
		if id == "" || title == "" {
			continue
		}
		created := it.CreatedAt
		if created.IsZero() {
			created = now
		}
		updated := it.UpdatedAt
		if updated.IsZero() {
			updated = created
		}
		status := mapLegacyTodoStatus(it.Status)
		detail := mergeLegacyTodoDetail(it)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO todos
			 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
			 VALUES (?, ?, ?, 'legacy', '', '', ?, '', ?, ?)`,
			id, title, detail, string(status),
			created.UTC().Format(time.RFC3339Nano), updated.UTC().Format(time.RFC3339Nano),
		); err != nil {
			return fmt.Errorf("store: migrate legacy todo %s: %w", id, err)
		}
	}
	return nil
}

// sortedLegacyTodoItems 按 CreatedAt 升序、再按 ID 升序排列旧版待办以维持稳定顺序。
func sortedLegacyTodoItems(m map[string]legacyTodoItem) []legacyTodoItem {
	out := make([]legacyTodoItem, 0, len(m))
	for id, it := range m {
		if strings.TrimSpace(it.ID) == "" {
			it.ID = id
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// mapLegacyInboxStatus 把旧 inbox 状态映射为统一 [engine.TodoStatus] 与备注。
func mapLegacyInboxStatus(status, lastError string) (engine.TodoStatus, string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "read":
		return engine.TodoDone, "migrated from read inbox"
	case "dead":
		return engine.TodoAbandoned, strings.TrimSpace(lastError)
	default:
		return engine.TodoPending, ""
	}
}

// mapLegacyTodoStatus 把旧 todo.json 状态映射为统一 [engine.TodoStatus]。
func mapLegacyTodoStatus(status string) engine.TodoStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case string(engine.TodoDone):
		return engine.TodoDone
	case string(engine.TodoAbandoned):
		return engine.TodoAbandoned
	case string(engine.TodoDeferred):
		return engine.TodoDeferred
	default:
		return engine.TodoPending
	}
}

// mergeLegacyTodoDetail 合并旧版 waiting_for、notify_target 与 notes 字段避免丢失信息。
func mergeLegacyTodoDetail(it legacyTodoItem) string {
	var parts []string
	if wf := strings.TrimSpace(it.WaitingFor); wf != "" {
		parts = append(parts, "waiting_for: "+wf)
	}
	if nt := strings.TrimSpace(it.NotifyTarget); nt != "" {
		parts = append(parts, "notify_target: "+nt)
	}
	if notes := strings.TrimSpace(it.Notes); notes != "" {
		parts = append(parts, notes)
	}
	return strings.Join(parts, "\n")
}

// normalizeTimeString 优先保留非空的 RFC3339Nano 时间文本，全部为空时回退当前 UTC 时间。
func normalizeTimeString(primary, fallback string) string {
	for _, raw := range []string{primary, fallback} {
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); err == nil {
			return t.UTC().Format(time.RFC3339Nano)
		}
	}
	return time.Now().UTC().Format(time.RFC3339Nano)
}
