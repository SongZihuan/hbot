package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/contract"
	_ "modernc.org/sqlite"
)

const (
	manifestFileName = "manifest.json"
	stateDBFileName  = "state.db"
	memoryDirName    = "memory"
	schemaVersion    = 2
)

// Manifest describes a bot's light state bundle without any credentials.
type Manifest struct {
	BotID         string    `json:"bot_id"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SQLiteStore implements contract.MemoryStore backed by state.db (WAL mode).
// Markdown files under <dataDir>/memory/ are owned by the notes starter MCP server.
type SQLiteStore struct {
	botID   string
	dataDir string
	db      *sql.DB
}

// Open opens (or initializes/migrates) a single-mind bot's light state bundle under dataDir.
func Open(botID, dataDir string) (*SQLiteStore, error) {
	if strings.TrimSpace(botID) == "" {
		return nil, fmt.Errorf("%w: botID is required", contract.ErrInvalidConfig)
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: dataDir is required", contract.ErrInvalidConfig)
	}
	memDir := filepath.Join(dataDir, memoryDirName)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return nil, fmt.Errorf("memory: create dir: %w", err)
	}
	if err := ensureManifest(botID, dataDir); err != nil {
		return nil, err
	}

	dbPath := filepath.Join(dataDir, stateDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("memory: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &SQLiteStore{
		botID:   botID,
		dataDir: dataDir,
		db:      db,
	}
	if err := s.initSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func ensureManifest(botID, dataDir string) error {
	path := filepath.Join(dataDir, manifestFileName)
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("memory: stat manifest: %w", err)
	}
	now := time.Now().UTC()
	m := Manifest{
		BotID:         botID,
		SchemaVersion: schemaVersion,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("memory: marshal manifest: %w", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("memory: write manifest: %w", err)
	}
	return nil
}

func (s *SQLiteStore) initSchema(ctx context.Context) error {
	pragmas := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
	}
	for _, p := range pragmas {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("memory: %s: %w", p, err)
		}
	}

	var ver int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil {
		return fmt.Errorf("memory: read user_version: %w", err)
	}
	if ver >= schemaVersion {
		return nil
	}

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS timeline (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			role TEXT NOT NULL,
			content TEXT NOT NULL DEFAULT '',
			tool_calls_json TEXT NOT NULL DEFAULT '',
			tool_result_json TEXT NOT NULL DEFAULT '',
			compacted INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_timeline_active ON timeline(compacted, id)`,
		`CREATE TABLE IF NOT EXISTS timeline_summary (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			summary TEXT NOT NULL DEFAULT '',
			compacted_up_to INTEGER NOT NULL DEFAULT 0,
			step_count INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS inbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			endpoint_id TEXT NOT NULL,
			event_id TEXT NOT NULL DEFAULT '',
			event_name TEXT NOT NULL DEFAULT '',
			cursor TEXT NOT NULL DEFAULT '',
			text TEXT NOT NULL DEFAULT '',
			raw_data TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'unread',
			policy TEXT NOT NULL DEFAULT '',
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			event_time TEXT NOT NULL,
			received_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_inbox_dedup ON inbox(endpoint_id, event_id) WHERE event_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_inbox_status ON inbox(status, id)`,
		`CREATE TABLE IF NOT EXISTS event_cursors (
			endpoint_id TEXT NOT NULL,
			event_name TEXT NOT NULL,
			cursor TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (endpoint_id, event_name)
		)`,
		`CREATE TABLE IF NOT EXISTS hooks (
			id TEXT PRIMARY KEY,
			slot TEXT NOT NULL,
			tool TEXT NOT NULL,
			args_template TEXT NOT NULL DEFAULT '{}',
			sort_order INTEGER NOT NULL DEFAULT 0,
			timeout_ms INTEGER NOT NULL DEFAULT 0,
			max_bytes INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS routines (
			name TEXT PRIMARY KEY,
			description TEXT NOT NULL DEFAULT '',
			input_schema TEXT NOT NULL DEFAULT '{}',
			steps_json TEXT NOT NULL DEFAULT '[]',
			output_template TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		fmt.Sprintf(`PRAGMA user_version=%d`, schemaVersion),
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("memory: migrate: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) AppendTimeline(ctx context.Context, msg contract.Message) (int64, error) {
	var tcJSON, trJSON []byte
	var err error
	if len(msg.ToolCalls) > 0 {
		tcJSON, err = json.Marshal(msg.ToolCalls)
		if err != nil {
			return 0, fmt.Errorf("memory: marshal tool_calls: %w", err)
		}
	}
	if msg.ToolResult != nil {
		trJSON, err = json.Marshal(msg.ToolResult)
		if err != nil {
			return 0, fmt.Errorf("memory: marshal tool_result: %w", err)
		}
	}
	ts := msg.CreatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO timeline (role, content, tool_calls_json, tool_result_json, compacted, created_at)
		 VALUES (?, ?, ?, ?, 0, ?)`,
		string(msg.Role), msg.Content, string(tcJSON), string(trJSON), ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, fmt.Errorf("memory: append timeline: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("memory: timeline last insert id: %w", err)
	}
	return id, nil
}

func (s *SQLiteStore) ListActiveTimeline(ctx context.Context, limit int) ([]contract.Message, error) {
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
		return nil, fmt.Errorf("memory: list active timeline: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.Message
	for rows.Next() {
		var id int64
		var role, content, tcJSON, trJSON, createdStr string
		if err := rows.Scan(&id, &role, &content, &tcJSON, &trJSON, &createdStr); err != nil {
			return nil, fmt.Errorf("memory: scan timeline: %w", err)
		}
		m := contract.Message{
			ID:      id,
			Role:    contract.Role(role),
			Content: content,
		}
		if tcJSON != "" {
			if err := json.Unmarshal([]byte(tcJSON), &m.ToolCalls); err != nil {
				return nil, fmt.Errorf("memory: unmarshal tool_calls: %w", err)
			}
		}
		if trJSON != "" {
			var tr contract.ToolResult
			if err := json.Unmarshal([]byte(trJSON), &tr); err != nil {
				return nil, fmt.Errorf("memory: unmarshal tool_result: %w", err)
			}
			m.ToolResult = &tr
		}
		if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
			m.CreatedAt = t
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate timeline: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) CompactTimeline(ctx context.Context, upToID int64, summary contract.TimelineSummary) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin compact tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if upToID > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE timeline SET compacted = 1 WHERE id <= ? AND compacted = 0`, upToID,
		); err != nil {
			return fmt.Errorf("memory: mark timeline compacted: %w", err)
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
		return fmt.Errorf("memory: upsert summary: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit compact tx: %w", err)
	}
	return nil
}

func (s *SQLiteStore) LoadSummary(ctx context.Context) (*contract.TimelineSummary, error) {
	var sum contract.TimelineSummary
	var updatedStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT summary, compacted_up_to, step_count, updated_at FROM timeline_summary WHERE id = 1`,
	).Scan(&sum.Summary, &sum.CompactedUpTo, &sum.StepCount, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("memory: load summary: %w", err)
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		sum.UpdatedAt = t
	}
	return &sum, nil
}

func (s *SQLiteStore) EnqueueInbox(ctx context.Context, ev contract.InboxEvent) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("memory: begin inbox tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	status := ev.Status
	if status == "" {
		status = contract.InboxUnread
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
		return 0, false, fmt.Errorf("memory: insert inbox: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("memory: inbox rows affected: %w", err)
	}

	if ev.Cursor != "" && ev.EventName != "" {
		if err := upsertCursorTx(ctx, tx, contract.EventCursor{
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
			return 0, false, fmt.Errorf("memory: commit dedup inbox tx: %w", err)
		}
		return 0, false, nil
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("memory: inbox last insert id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("memory: commit inbox tx: %w", err)
	}
	return id, true, nil
}

func (s *SQLiteStore) ListInbox(ctx context.Context, status contract.InboxStatus, limit int) ([]contract.InboxEvent, error) {
	var rows *sql.Rows
	var err error
	if status == "" {
		if limit > 0 {
			rows, err = s.db.QueryContext(ctx,
				`SELECT id, endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at
				 FROM inbox ORDER BY id ASC LIMIT ?`, limit)
		} else {
			rows, err = s.db.QueryContext(ctx,
				`SELECT id, endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at
				 FROM inbox ORDER BY id ASC`)
		}
	} else {
		if limit > 0 {
			rows, err = s.db.QueryContext(ctx,
				`SELECT id, endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at
				 FROM inbox WHERE status = ? ORDER BY id ASC LIMIT ?`, string(status), limit)
		} else {
			rows, err = s.db.QueryContext(ctx,
				`SELECT id, endpoint_id, event_id, event_name, cursor, text, raw_data, status, policy, attempts, last_error, event_time, received_at
				 FROM inbox WHERE status = ? ORDER BY id ASC`, string(status))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("memory: list inbox: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.InboxEvent
	for rows.Next() {
		var ev contract.InboxEvent
		var rawData, statusStr, eventTimeStr, receivedStr string
		if err := rows.Scan(
			&ev.ID, &ev.EndpointID, &ev.EventID, &ev.EventName, &ev.Cursor,
			&ev.Text, &rawData, &statusStr, &ev.Policy, &ev.Attempts,
			&ev.LastError, &eventTimeStr, &receivedStr,
		); err != nil {
			return nil, fmt.Errorf("memory: scan inbox: %w", err)
		}
		ev.Status = contract.InboxStatus(statusStr)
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
		return nil, fmt.Errorf("memory: iterate inbox: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) MarkInboxRead(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin mark read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE inbox SET status = ? WHERE id = ?`, string(contract.InboxRead), id,
		); err != nil {
			return fmt.Errorf("memory: mark inbox read %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit mark read tx: %w", err)
	}
	return nil
}

func (s *SQLiteStore) RecordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin failure tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, id := range ids {
		var attempts int
		err := tx.QueryRowContext(ctx, `SELECT attempts FROM inbox WHERE id = ?`, id).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("memory: read inbox attempts %d: %w", id, err)
		}
		attempts++
		nextStatus := contract.InboxUnread
		if maxAttempts > 0 && attempts >= maxAttempts {
			nextStatus = contract.InboxDead
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE inbox SET attempts = ?, last_error = ?, status = ? WHERE id = ? AND status != ?`,
			attempts, errMsg, string(nextStatus), id, string(contract.InboxRead),
		); err != nil {
			return fmt.Errorf("memory: update inbox failure %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit failure tx: %w", err)
	}
	return nil
}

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
		return "", fmt.Errorf("memory: get cursor: %w", err)
	}
	return cursor, nil
}

func (s *SQLiteStore) SaveEventCursor(ctx context.Context, cursor contract.EventCursor) error {
	return upsertCursorExec(ctx, s.db, cursor)
}

func upsertCursorTx(ctx context.Context, tx *sql.Tx, cursor contract.EventCursor) error {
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
		return fmt.Errorf("memory: save cursor: %w", err)
	}
	return nil
}

func upsertCursorExec(ctx context.Context, db *sql.DB, cursor contract.EventCursor) error {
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
		return fmt.Errorf("memory: save cursor: %w", err)
	}
	return nil
}

func (s *SQLiteStore) PutHook(ctx context.Context, h contract.HookSpec) error {
	if strings.TrimSpace(h.ID) == "" {
		return fmt.Errorf("%w: hook id is required", contract.ErrInvalidConfig)
	}
	if !h.Slot.Valid() {
		return fmt.Errorf("%w: invalid hook slot %q", contract.ErrInvalidConfig, h.Slot)
	}
	if strings.TrimSpace(h.Tool) == "" {
		return fmt.Errorf("%w: hook tool is required", contract.ErrInvalidConfig)
	}
	args := "{}"
	if len(h.ArgsTemplate) > 0 {
		args = string(h.ArgsTemplate)
	}
	ts := h.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO hooks (id, slot, tool, args_template, sort_order, timeout_ms, max_bytes, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			slot=excluded.slot,
			tool=excluded.tool,
			args_template=excluded.args_template,
			sort_order=excluded.sort_order,
			timeout_ms=excluded.timeout_ms,
			max_bytes=excluded.max_bytes,
			updated_at=excluded.updated_at`,
		h.ID, string(h.Slot), h.Tool, args, h.Order, h.TimeoutMs, h.MaxBytes, ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("memory: put hook: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteHook(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM hooks WHERE id = ?`, id); err != nil {
		return fmt.Errorf("memory: delete hook: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListHooks(ctx context.Context, slot contract.HookSlot) ([]contract.HookSpec, error) {
	var rows *sql.Rows
	var err error
	if slot == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, slot, tool, args_template, sort_order, timeout_ms, max_bytes, updated_at
			 FROM hooks ORDER BY slot ASC, sort_order ASC, id ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, slot, tool, args_template, sort_order, timeout_ms, max_bytes, updated_at
			 FROM hooks WHERE slot = ? ORDER BY sort_order ASC, id ASC`, string(slot))
	}
	if err != nil {
		return nil, fmt.Errorf("memory: list hooks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.HookSpec
	for rows.Next() {
		var h contract.HookSpec
		var slotStr, argsStr, updatedStr string
		if err := rows.Scan(&h.ID, &slotStr, &h.Tool, &argsStr, &h.Order, &h.TimeoutMs, &h.MaxBytes, &updatedStr); err != nil {
			return nil, fmt.Errorf("memory: scan hook: %w", err)
		}
		h.Slot = contract.HookSlot(slotStr)
		if argsStr != "" {
			h.ArgsTemplate = json.RawMessage(argsStr)
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			h.UpdatedAt = t
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate hooks: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) PutRoutine(ctx context.Context, r contract.RoutineSpec) error {
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("%w: routine name is required", contract.ErrInvalidConfig)
	}
	schema := "{}"
	if len(r.InputSchema) > 0 {
		schema = string(r.InputSchema)
	}
	stepsRaw, err := json.Marshal(r.Steps)
	if err != nil {
		return fmt.Errorf("memory: marshal routine steps: %w", err)
	}
	ts := r.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO routines (name, description, input_schema, steps_json, output_template, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
			description=excluded.description,
			input_schema=excluded.input_schema,
			steps_json=excluded.steps_json,
			output_template=excluded.output_template,
			updated_at=excluded.updated_at`,
		r.Name, r.Description, schema, string(stepsRaw), r.OutputTemplate, ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("memory: put routine: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteRoutine(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM routines WHERE name = ?`, name); err != nil {
		return fmt.Errorf("memory: delete routine: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListRoutines(ctx context.Context) ([]contract.RoutineSpec, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, description, input_schema, steps_json, output_template, updated_at
		 FROM routines ORDER BY name ASC`)
	if err != nil {
		return nil, fmt.Errorf("memory: list routines: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.RoutineSpec
	for rows.Next() {
		var r contract.RoutineSpec
		var schemaStr, stepsStr, updatedStr string
		if err := rows.Scan(&r.Name, &r.Description, &schemaStr, &stepsStr, &r.OutputTemplate, &updatedStr); err != nil {
			return nil, fmt.Errorf("memory: scan routine: %w", err)
		}
		if schemaStr != "" {
			r.InputSchema = json.RawMessage(schemaStr)
		}
		if stepsStr != "" {
			if err := json.Unmarshal([]byte(stepsStr), &r.Steps); err != nil {
				return nil, fmt.Errorf("memory: unmarshal routine steps: %w", err)
			}
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			r.UpdatedAt = t
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate routines: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}
