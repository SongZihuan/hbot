package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// cronTimeLayout 是固定宽度的 UTC 时间格式，保证 SQLite 中 fire_at 字符串比较与时间序严格一致。
//
// 不能使用 time.RFC3339Nano，因为整秒会省略小数部分导致 'Z' > '.' 的字典序错乱。
const cronTimeLayout = "2006-01-02T15:04:05.000000000Z"

// deferCronPrefix 是推迟待办所用定时条目的 ID 前缀，与引擎约定保持一致。
const deferCronPrefix = "defer-todo-"

// formatCronTime 把时间转为固定宽度的 UTC 文本。
func formatCronTime(t time.Time) string {
	return t.UTC().Format(cronTimeLayout)
}

// parseCronTime 解析 cron_jobs 表中保存的固定宽度 UTC 时间文本。
func parseCronTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(cronTimeLayout, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// cronWritePayload 封装事务内创建或更新定时条目的规范化参数。
type cronWritePayload struct {
	// id 是定时逻辑 ID。
	id string
	// fireAt 是触发时间（UTC）。
	fireAt time.Time
	// fireStr 是固定宽度 UTC 触发时间文本。
	fireStr string
	// reason 是唤醒原因。
	reason string
	// payload 是附加 JSON 载荷原始字节。
	payload []byte
	// payloadStr 是附加 JSON 载荷文本。
	payloadStr string
	// todoID 是关联待办 ID。
	todoID string
	// now 是创建或更新时间（UTC）。
	now time.Time
	// nowStr 是固定宽度 UTC 更新时间文本。
	nowStr string
}

// ScheduleCron 在事务内创建或更新同 ID 的 pending 定时条目。
func (s *Store) ScheduleCron(ctx context.Context, in engine.CronScheduleInput) (engine.CronEntry, error) {
	if in.FireAt.IsZero() {
		return engine.CronEntry{}, errors.New("fire_at is required")
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	w := cronWritePayload{
		id:         strings.TrimSpace(in.ID),
		fireAt:     in.FireAt.UTC(),
		fireStr:    formatCronTime(in.FireAt),
		reason:     in.Reason,
		payload:    in.Payload,
		payloadStr: string(in.Payload),
		todoID:     in.TodoID,
		now:        now,
		nowStr:     formatCronTime(now),
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return engine.CronEntry{}, fmt.Errorf("store: begin schedule cron tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	entry, err := upsertPendingCronTx(ctx, tx, w)
	if err != nil {
		return engine.CronEntry{}, err
	}
	if err := tx.Commit(); err != nil {
		return engine.CronEntry{}, fmt.Errorf("store: commit schedule cron tx: %w", err)
	}
	return entry, nil
}

// upsertPendingCronTx 在事务内更新既有同 ID 的 pending 定时，或插入新记录。
func upsertPendingCronTx(ctx context.Context, tx *sql.Tx, w cronWritePayload) (engine.CronEntry, error) {
	if w.id == "" {
		id, err := nextCronIDTx(ctx, tx)
		if err != nil {
			return engine.CronEntry{}, err
		}
		w.id = id
		return insertPendingCronTx(ctx, tx, w)
	}
	entry, updated, err := tryUpdatePendingCronTx(ctx, tx, w)
	if err != nil {
		return engine.CronEntry{}, err
	}
	if updated {
		return entry, nil
	}
	return insertPendingCronTx(ctx, tx, w)
}

// tryUpdatePendingCronTx 若存在同 ID 的 pending 记录则就地更新并返回 updated=true。
func tryUpdatePendingCronTx(ctx context.Context, tx *sql.Tx, w cronWritePayload) (engine.CronEntry, bool, error) {
	var seq int64
	var createdStr string
	err := tx.QueryRowContext(ctx,
		`SELECT seq, created_at FROM cron_jobs WHERE id = ? AND status = ?`, w.id, string(engine.CronPending),
	).Scan(&seq, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.CronEntry{}, false, nil
	}
	if err != nil {
		return engine.CronEntry{}, false, fmt.Errorf("store: query pending cron %q: %w", w.id, err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE cron_jobs SET fire_at = ?, reason = ?, payload = ?, todo_id = ?, updated_at = ? WHERE seq = ?`,
		w.fireStr, w.reason, w.payloadStr, w.todoID, w.nowStr, seq,
	); err != nil {
		return engine.CronEntry{}, false, fmt.Errorf("store: update cron %q: %w", w.id, err)
	}
	return engine.CronEntry{
		Seq: seq, ID: w.id, FireAt: w.fireAt, Reason: w.reason, Payload: append([]byte(nil), w.payload...),
		TodoID: w.todoID, Status: engine.CronPending, CreatedAt: parseCronTime(createdStr), UpdatedAt: w.now,
	}, true, nil
}

// insertPendingCronTx 在事务内插入一条新的 pending 定时记录。
func insertPendingCronTx(ctx context.Context, tx *sql.Tx, w cronWritePayload) (engine.CronEntry, error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO cron_jobs (id, fire_at, reason, payload, todo_id, status, fired_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)`,
		w.id, w.fireStr, w.reason, w.payloadStr, w.todoID, string(engine.CronPending), w.nowStr, w.nowStr,
	)
	if err != nil {
		return engine.CronEntry{}, fmt.Errorf("store: insert cron %q: %w", w.id, err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return engine.CronEntry{}, fmt.Errorf("store: cron last insert id: %w", err)
	}
	return engine.CronEntry{
		Seq: seq, ID: w.id, FireAt: w.fireAt, Reason: w.reason, Payload: append([]byte(nil), w.payload...),
		TodoID: w.todoID, Status: engine.CronPending, CreatedAt: w.now, UpdatedAt: w.now,
	}, nil
}

// nextCronIDTx 生成与现有 pending 定时不冲突的 C<n> 编号。
func nextCronIDTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var maxSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM cron_jobs`).Scan(&maxSeq); err != nil {
		return "", fmt.Errorf("store: query max cron seq: %w", err)
	}
	for n := maxSeq + 1; ; n++ {
		id := fmt.Sprintf("C%d", n)
		var existing string
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM cron_jobs WHERE id = ? AND status = ?`,
			id, string(engine.CronPending),
		).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return id, nil
		}
		if err != nil {
			return "", fmt.Errorf("store: check cron id %q: %w", id, err)
		}
	}
}

// CancelCron 将指定 ID 的 pending 定时条目置为 cancelled。
func (s *Store) CancelCron(ctx context.Context, id string) (bool, error) {
	nowStr := formatCronTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx,
		`UPDATE cron_jobs SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(engine.CronCancelled), nowStr, strings.TrimSpace(id), string(engine.CronPending),
	)
	if err != nil {
		return false, fmt.Errorf("store: cancel cron %q: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cancel cron rows affected: %w", err)
	}
	return affected > 0, nil
}

// CancelCronsByTodo 取消绑定到 todoID 或使用确定性推迟 ID 的全部 pending 定时条目。
func (s *Store) CancelCronsByTodo(ctx context.Context, todoID string) (int, error) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return 0, nil
	}
	nowStr := formatCronTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx,
		`UPDATE cron_jobs SET status = ?, updated_at = ?
		 WHERE status = ? AND (todo_id = ? OR id = ?)`,
		string(engine.CronCancelled), nowStr, string(engine.CronPending), todoID, deferCronPrefix+todoID,
	)
	if err != nil {
		return 0, fmt.Errorf("store: cancel crons for todo %q: %w", todoID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: cancel crons by todo rows affected: %w", err)
	}
	return int(affected), nil
}

// ListCrons 按触发时间升序、序号升序返回定时条目；status 为空时返回全部状态。
func (s *Store) ListCrons(ctx context.Context, status engine.CronStatus) ([]engine.CronEntry, error) {
	const cols = `SELECT seq, id, fire_at, reason, payload, todo_id, status, fired_at, created_at, updated_at
		FROM cron_jobs`
	var rows *sql.Rows
	var err error
	if status == "" {
		rows, err = s.db.QueryContext(ctx, cols+` ORDER BY fire_at ASC, seq ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, cols+` WHERE status = ? ORDER BY fire_at ASC, seq ASC`, string(status))
	}
	if err != nil {
		return nil, fmt.Errorf("store: list crons: %w", err)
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
		return nil, fmt.Errorf("store: iterate crons: %w", err)
	}
	return out, nil
}

// FireDueCrons 在单事务内把所有到点的 pending 定时标为 fired 并幂等写入统一 todos 表。
func (s *Store) FireDueCrons(ctx context.Context, now time.Time) (engine.CronFireResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowStr := formatCronTime(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return engine.CronFireResult{}, fmt.Errorf("store: begin fire crons tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	due, err := listDueCronsTx(ctx, tx, nowStr)
	if err != nil {
		return engine.CronFireResult{}, err
	}

	var res engine.CronFireResult
	for i := range due {
		entry := &due[i]
		upd, err := tx.ExecContext(ctx,
			`UPDATE cron_jobs SET status = ?, fired_at = ?, updated_at = ?
			 WHERE seq = ? AND status = ?`,
			string(engine.CronFired), nowStr, nowStr, entry.Seq, string(engine.CronPending),
		)
		if err != nil {
			return engine.CronFireResult{}, fmt.Errorf("store: fire cron %q: %w", entry.ID, err)
		}
		if affected, _ := upd.RowsAffected(); affected == 0 {
			continue
		}
		entry.Status = engine.CronFired
		entry.FiredAt = now
		entry.UpdatedAt = now
		newly, err := insertCronTodoTx(ctx, tx, *entry)
		if err != nil {
			return engine.CronFireResult{}, err
		}
		if newly {
			res.NewlyNotified++
		}
		res.Fired = append(res.Fired, *entry)
	}

	var nextRaw sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT MIN(fire_at) FROM cron_jobs WHERE status = ?`, string(engine.CronPending),
	).Scan(&nextRaw); err != nil {
		return engine.CronFireResult{}, fmt.Errorf("store: query next cron fire_at: %w", err)
	}
	if nextRaw.Valid {
		res.NextFireAt = parseCronTime(nextRaw.String)
	}
	if err := tx.Commit(); err != nil {
		return engine.CronFireResult{}, fmt.Errorf("store: commit fire crons tx: %w", err)
	}
	return res, nil
}

// listDueCronsTx 查询事务内所有已到点的 pending 条目并提前关闭 rows。
func listDueCronsTx(ctx context.Context, tx *sql.Tx, nowStr string) ([]engine.CronEntry, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT seq, id, fire_at, reason, payload, todo_id, status, fired_at, created_at, updated_at
		 FROM cron_jobs
		 WHERE status = ? AND fire_at <= ?
		 ORDER BY fire_at ASC, seq ASC`,
		string(engine.CronPending), nowStr,
	)
	if err != nil {
		return nil, fmt.Errorf("store: query due crons: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var due []engine.CronEntry
	for rows.Next() {
		entry, err := scanCronRow(rows)
		if err != nil {
			return nil, err
		}
		due = append(due, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate due crons: %w", err)
	}
	return due, nil
}

// insertCronTodoTx 在事务内以 (cron, CronEventID) 幂等键将到点定时写入统一 todos 表。
func insertCronTodoTx(ctx context.Context, tx *sql.Tx, entry engine.CronEntry) (bool, error) {
	obs := engine.CronTodoObservation(entry)
	id, err := nextTodoIDTx(ctx, tx)
	if err != nil {
		return false, err
	}
	title, detail := observationTitleAndDetail(obs)
	nowStr := obs.Timestamp.UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO todos
		 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		id, title, detail, obs.EndpointID, obs.EventName, obs.EventID,
		string(engine.TodoPending), nowStr, nowStr,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert cron todo %q: %w", entry.ID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cron todo rows affected: %w", err)
	}
	return affected > 0, nil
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
