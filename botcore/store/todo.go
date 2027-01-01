package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// maxTodoTitleBytes 限制从外部观察自动提取的待办标题字节数。
const maxTodoTitleBytes = 120

// EnqueueObservation 在单事务内将外部观察幂等写入 todos 表并同步推进游标。
//
// 返回值：
//   - newly == true：这是新事件，已以 [storecontract.TodoPending] 状态入队。
//   - newly == false：命中 (source, event_id) 唯一索引的重复事件，仅推进 cursor 后返回零值 item。
func (s *Store) EnqueueObservation(ctx context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return storecontract.TodoItem{}, false, fmt.Errorf("store: begin enqueue tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := obs.Timestamp
	if now.IsZero() {
		now = time.Now().UTC()
	}
	id, err := nextTodoIDTx(ctx, tx)
	if err != nil {
		return storecontract.TodoItem{}, false, err
	}
	title, detail := observationTitleAndDetail(obs)
	nowStr := now.UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO todos
		 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		id, title, detail, obs.EndpointID, obs.EventName, obs.EventID,
		string(storecontract.TodoPending), nowStr, nowStr,
	)
	if err != nil {
		return storecontract.TodoItem{}, false, fmt.Errorf("store: insert observation todo: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return storecontract.TodoItem{}, false, fmt.Errorf("store: observation rows affected: %w", err)
	}

	if obs.Cursor != "" && obs.EventName != "" {
		if err := upsertCursorTx(ctx, tx, storecontract.CursorRecord{
			EndpointID: obs.EndpointID,
			EventName:  obs.EventName,
			Cursor:     obs.Cursor,
			UpdatedAt:  now,
		}); err != nil {
			return storecontract.TodoItem{}, false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return storecontract.TodoItem{}, false, fmt.Errorf("store: commit enqueue tx: %w", err)
	}
	if affected == 0 {
		return storecontract.TodoItem{}, false, nil
	}
	return storecontract.TodoItem{
		ID:        id,
		Title:     title,
		Detail:    detail,
		Source:    obs.EndpointID,
		EventName: obs.EventName,
		EventID:   obs.EventID,
		Status:    storecontract.TodoPending,
		CreatedAt: now.UTC(),
		UpdatedAt: now.UTC(),
	}, true, nil
}

// CreateTodo 创建并持久化一条 [storecontract.TodoPending] 待办；显式 ID 已存在时返回错误不覆盖。
func (s *Store) CreateTodo(ctx context.Context, in storecontract.TodoCreateInput) (storecontract.TodoItem, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return storecontract.TodoItem{}, errors.New("title is required")
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "self"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: begin create todo tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	id, err := resolveCreateTodoIDTx(ctx, tx, in.ID)
	if err != nil {
		return storecontract.TodoItem{}, err
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO todos
		 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
		 VALUES (?, ?, ?, ?, '', '', ?, '', ?, ?)`,
		id, title, in.Detail, source, string(storecontract.TodoPending), nowStr, nowStr,
	); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: insert todo: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: commit create todo tx: %w", err)
	}
	return storecontract.TodoItem{
		ID:        id,
		Title:     title,
		Detail:    in.Detail,
		Source:    source,
		Status:    storecontract.TodoPending,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

// UpdateTodo 按补丁字段更新一条 pending 待办的标题或详情。
func (s *Store) UpdateTodo(ctx context.Context, in storecontract.TodoUpdateInput) (storecontract.TodoItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: begin update todo tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	item, err := getTodoTx(ctx, tx, in.ID)
	if err != nil {
		return storecontract.TodoItem{}, err
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending (status=%s)", item.ID, item.Status)
	}
	if in.Title != nil {
		trimmed := strings.TrimSpace(*in.Title)
		if trimmed == "" {
			return storecontract.TodoItem{}, errors.New("title cannot be empty")
		}
		item.Title = trimmed
	}
	if in.Detail != nil {
		item.Detail = *in.Detail
	}
	item.UpdatedAt = time.Now().UTC()
	if _, err := tx.ExecContext(ctx,
		`UPDATE todos SET title = ?, detail = ?, updated_at = ? WHERE id = ?`,
		item.Title, item.Detail, item.UpdatedAt.Format(time.RFC3339Nano), item.ID,
	); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: update todo %q: %w", item.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: commit update todo tx: %w", err)
	}
	return item, nil
}

// ResolveTodo 将一条 pending 待办设为 done、abandoned 或 deferred 并移出活跃队列。
func (s *Store) ResolveTodo(ctx context.Context, in storecontract.TodoResolveInput) (storecontract.TodoItem, error) {
	if !isTerminalTodoStatus(in.Status) {
		return storecontract.TodoItem{}, fmt.Errorf("invalid resolve status %q", in.Status)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: begin resolve todo tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	item, err := getTodoTx(ctx, tx, in.ID)
	if err != nil {
		return storecontract.TodoItem{}, err
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending (status=%s)", item.ID, item.Status)
	}
	item.Status = in.Status
	item.Resolution = in.Resolution
	item.UpdatedAt = time.Now().UTC()
	if _, err := tx.ExecContext(ctx,
		`UPDATE todos SET status = ?, resolution = ?, updated_at = ? WHERE id = ?`,
		string(item.Status), item.Resolution, item.UpdatedAt.Format(time.RFC3339Nano), item.ID,
	); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: resolve todo %q: %w", item.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: commit resolve todo tx: %w", err)
	}
	return item, nil
}

// GetTodo 按 ID 读取单条待办；不存在时返回包裹 [storecontract.ErrNotFound] 的错误。
func (s *Store) GetTodo(ctx context.Context, id string) (storecontract.TodoItem, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at
		 FROM todos WHERE id = ?`, id,
	)
	return scanTodoRow(row, id)
}

// ListTodos 按 seq 升序全量返回待办；status 为空时返回全部状态。
func (s *Store) ListTodos(ctx context.Context, status storecontract.TodoStatus) ([]storecontract.TodoItem, error) {
	const cols = `SELECT id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at FROM todos`
	var rows *sql.Rows
	var err error
	if status == "" {
		rows, err = s.db.QueryContext(ctx, cols+` ORDER BY seq ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, cols+` WHERE status = ? ORDER BY seq ASC`, string(status))
	}
	if err != nil {
		return nil, fmt.Errorf("store: list todos: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []storecontract.TodoItem
	for rows.Next() {
		item, err := scanTodoRow(rows, "")
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate todos: %w", err)
	}
	return out, nil
}

// getTodoTx 在事务内按 ID 读取待办。
func getTodoTx(ctx context.Context, tx *sql.Tx, id string) (storecontract.TodoItem, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at
		 FROM todos WHERE id = ?`, id,
	)
	return scanTodoRow(row, id)
}

// todoScanner 统一抽象 *sql.Row 与 *sql.Rows 的 Scan 方法。
type todoScanner interface {
	Scan(dest ...any) error
}

// scanTodoRow 把查询行解码为 [storecontract.TodoItem]。
func scanTodoRow(sc todoScanner, id string) (storecontract.TodoItem, error) {
	var item storecontract.TodoItem
	var statusStr, createdStr, updatedStr string
	err := sc.Scan(
		&item.ID, &item.Title, &item.Detail, &item.Source,
		&item.EventName, &item.EventID, &statusStr, &item.Resolution,
		&createdStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return storecontract.TodoItem{}, fmt.Errorf("%w: todo %q", storecontract.ErrNotFound, id)
	}
	if err != nil {
		return storecontract.TodoItem{}, fmt.Errorf("store: scan todo: %w", err)
	}
	item.Status = storecontract.TodoStatus(statusStr)
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		item.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		item.UpdatedAt = t
	}
	return item, nil
}

// resolveCreateTodoIDTx 校验显式待办 ID 不重复，或自动生成下一个不冲突的 T<n> 编号。
func resolveCreateTodoIDTx(ctx context.Context, tx *sql.Tx, requested string) (string, error) {
	id := strings.TrimSpace(requested)
	if id == "" {
		return nextTodoIDTx(ctx, tx)
	}
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT id FROM todos WHERE id = ?`, id).Scan(&existing)
	if err == nil {
		return "", fmt.Errorf("todo %q already exists", id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: check todo %q: %w", id, err)
	}
	return id, nil
}

// nextTodoIDTx 基于现有 T<n> 编号计算下一个不冲突的自增 ID。
func nextTodoIDTx(ctx context.Context, tx *sql.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM todos WHERE id LIKE 'T%'`)
	if err != nil {
		return "", fmt.Errorf("store: scan todo ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var maxNum int64
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", fmt.Errorf("store: scan todo id: %w", err)
		}
		if n, err := strconv.ParseInt(strings.TrimPrefix(id, "T"), 10, 64); err == nil && n > maxNum {
			maxNum = n
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("store: iterate todo ids: %w", err)
	}
	return fmt.Sprintf("T%d", maxNum+1), nil
}

// observationTitleAndDetail 从外部观察提取可读标题与完整详情。
func observationTitleAndDetail(obs storecontract.ObservationRecord) (title, detail string) {
	text := strings.TrimSpace(obs.Text)
	if line, _, ok := strings.Cut(text, "\n"); ok {
		text = strings.TrimSpace(line)
	}
	switch {
	case text != "":
		title = truncateUTF8(text, maxTodoTitleBytes)
	case strings.TrimSpace(obs.EventName) != "":
		title = strings.TrimSpace(obs.EventName)
	default:
		title = "external event"
	}
	if len(obs.RawData) > 0 {
		detail = string(obs.RawData)
	} else {
		detail = obs.Text
	}
	return title, detail
}

// truncateUTF8 按 UTF-8 字符边界截断 s；maxBytes <=0 或未超长时原样返回。
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}

// isTerminalTodoStatus 判断目标状态是否属于关闭待办的合法结局。
func isTerminalTodoStatus(st storecontract.TodoStatus) bool {
	return st == storecontract.TodoDone || st == storecontract.TodoAbandoned || st == storecontract.TodoDeferred
}
