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
	schemaVersion    = 1
)

// Manifest describes a bot's light state bundle without any credentials.
type Manifest struct {
	BotID         string    `json:"bot_id"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SQLiteStore implements contract.MemoryStore backed by state.db (WAL + FTS5)
// and Markdown files under <dataDir>/memory/.
type SQLiteStore struct {
	botID   string
	dataDir string
	memDir  string
	db      *sql.DB
}

// Open opens (or initializes) a single bot's light state bundle under dataDir.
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
		memDir:  memDir,
		db:      db,
	}
	if err := s.initSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.syncMarkdownFiles(context.Background()); err != nil {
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
		`CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT NOT NULL DEFAULT '',
			tool_calls_json TEXT NOT NULL DEFAULT '',
			tool_result_json TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, id)`,
		`CREATE TABLE IF NOT EXISTS checkpoints (
			session_id TEXT PRIMARY KEY,
			summary TEXT NOT NULL DEFAULT '',
			last_event_id TEXT NOT NULL DEFAULT '',
			step_count INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS event_cursors (
			endpoint_id TEXT NOT NULL,
			event_name TEXT NOT NULL,
			cursor TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (endpoint_id, event_name)
		)`,
		`CREATE TABLE IF NOT EXISTS event_dedup (
			endpoint_id TEXT NOT NULL,
			event_id TEXT NOT NULL,
			seen_at TEXT NOT NULL,
			PRIMARY KEY (endpoint_id, event_id)
		)`,
		`CREATE TABLE IF NOT EXISTS memory_docs (
			doc_key TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(doc_key, title, content)`,
		fmt.Sprintf(`PRAGMA user_version=%d`, schemaVersion),
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("memory: migrate: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) syncMarkdownFiles(ctx context.Context) error {
	entries, err := os.ReadDir(s.memDir)
	if err != nil {
		return fmt.Errorf("memory: read memory dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".md")
		data, err := os.ReadFile(filepath.Join(s.memDir, e.Name()))
		if err != nil {
			return fmt.Errorf("memory: read %s: %w", e.Name(), err)
		}
		info, err := e.Info()
		updated := time.Now().UTC()
		if err == nil {
			updated = info.ModTime().UTC()
		}
		title, content := parseMarkdownTitle(key, string(data))
		if err := s.upsertDoc(ctx, contract.MemoryEntry{
			Key:       key,
			Title:     title,
			Content:   content,
			UpdatedAt: updated,
		}); err != nil {
			return err
		}
	}
	return nil
}

func parseMarkdownTitle(fallbackKey, raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "# ") {
		if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
			return strings.TrimSpace(trimmed[2:idx]), strings.TrimSpace(trimmed[idx+1:])
		}
		return strings.TrimSpace(trimmed[2:]), ""
	}
	return fallbackKey, trimmed
}

func sanitizeDocKey(key string) (string, error) {
	k := strings.TrimSpace(key)
	if k == "" || strings.ContainsAny(k, `/\`) || strings.Contains(k, "..") {
		return "", fmt.Errorf("%w: invalid memory key %q", contract.ErrInvalidConfig, key)
	}
	return k, nil
}

func (s *SQLiteStore) AppendMessage(ctx context.Context, sessionID string, msg contract.Message) error {
	var tcJSON, trJSON []byte
	var err error
	if len(msg.ToolCalls) > 0 {
		tcJSON, err = json.Marshal(msg.ToolCalls)
		if err != nil {
			return fmt.Errorf("memory: marshal tool_calls: %w", err)
		}
	}
	if msg.ToolResult != nil {
		trJSON, err = json.Marshal(msg.ToolResult)
		if err != nil {
			return fmt.Errorf("memory: marshal tool_result: %w", err)
		}
	}
	ts := msg.CreatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO messages (session_id, role, content, tool_calls_json, tool_result_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		sessionID, string(msg.Role), msg.Content, string(tcJSON), string(trJSON), ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("memory: append message: %w", err)
	}
	return nil
}

func (s *SQLiteStore) ListMessages(ctx context.Context, sessionID string, limit int) ([]contract.Message, error) {
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT role, content, tool_calls_json, tool_result_json, created_at FROM (
				SELECT id, role, content, tool_calls_json, tool_result_json, created_at
				FROM messages WHERE session_id = ? ORDER BY id DESC LIMIT ?
			) ORDER BY id ASC`,
			sessionID, limit,
		)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT role, content, tool_calls_json, tool_result_json, created_at
			 FROM messages WHERE session_id = ? ORDER BY id ASC`,
			sessionID,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: list messages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.Message
	for rows.Next() {
		var role, content, tcJSON, trJSON, createdStr string
		if err := rows.Scan(&role, &content, &tcJSON, &trJSON, &createdStr); err != nil {
			return nil, fmt.Errorf("memory: scan message: %w", err)
		}
		m := contract.Message{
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
		return nil, fmt.Errorf("memory: iterate messages: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) SaveCheckpoint(ctx context.Context, cp contract.Checkpoint) error {
	ts := cp.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO checkpoints (session_id, summary, last_event_id, step_count, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET
			summary=excluded.summary,
			last_event_id=excluded.last_event_id,
			step_count=excluded.step_count,
			updated_at=excluded.updated_at`,
		cp.SessionID, cp.Summary, cp.LastEventID, cp.StepCount, ts.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("memory: save checkpoint: %w", err)
	}
	return nil
}

func (s *SQLiteStore) LoadCheckpoint(ctx context.Context, sessionID string) (*contract.Checkpoint, error) {
	var cp contract.Checkpoint
	var updatedStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_id, summary, last_event_id, step_count, updated_at FROM checkpoints WHERE session_id = ?`,
		sessionID,
	).Scan(&cp.SessionID, &cp.Summary, &cp.LastEventID, &cp.StepCount, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("memory: load checkpoint: %w", err)
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		cp.UpdatedAt = t
	}
	return &cp, nil
}

func (s *SQLiteStore) PutMemory(ctx context.Context, entry contract.MemoryEntry) error {
	key, err := sanitizeDocKey(entry.Key)
	if err != nil {
		return err
	}
	entry.Key = key
	if entry.Title == "" {
		entry.Title = key
	}
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = time.Now().UTC()
	}

	mdContent := fmt.Sprintf("# %s\n\n%s\n", entry.Title, strings.TrimSpace(entry.Content))
	mdPath := filepath.Join(s.memDir, key+".md")
	if err := os.WriteFile(mdPath, []byte(mdContent), 0o600); err != nil {
		return fmt.Errorf("memory: write markdown: %w", err)
	}
	return s.upsertDoc(ctx, entry)
}

func (s *SQLiteStore) upsertDoc(ctx context.Context, entry contract.MemoryEntry) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO memory_docs (doc_key, title, content, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(doc_key) DO UPDATE SET
			title=excluded.title,
			content=excluded.content,
			updated_at=excluded.updated_at`,
		entry.Key, entry.Title, entry.Content, entry.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return fmt.Errorf("memory: upsert doc: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_fts WHERE doc_key = ?`, entry.Key); err != nil {
		return fmt.Errorf("memory: delete fts: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memory_fts (doc_key, title, content) VALUES (?, ?, ?)`,
		entry.Key, entry.Title, entry.Content,
	); err != nil {
		return fmt.Errorf("memory: insert fts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: commit doc: %w", err)
	}
	return nil
}

func (s *SQLiteStore) SearchMemory(ctx context.Context, query string, limit int) ([]contract.MemoryEntry, error) {
	if limit <= 0 {
		limit = 5
	}
	q := strings.TrimSpace(query)
	var rows *sql.Rows
	var err error
	if q == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT doc_key, title, content, updated_at FROM memory_docs ORDER BY updated_at DESC LIMIT ?`,
			limit,
		)
	} else {
		matchQuery := buildFTSQuery(q)
		if matchQuery == "" {
			return nil, nil
		}
		rows, err = s.db.QueryContext(ctx,
			`SELECT d.doc_key, d.title, d.content, d.updated_at
			 FROM memory_fts f
			 JOIN memory_docs d ON d.doc_key = f.doc_key
			 WHERE memory_fts MATCH ?
			 ORDER BY rank
			 LIMIT ?`,
			matchQuery, limit,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: search: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []contract.MemoryEntry
	for rows.Next() {
		var e contract.MemoryEntry
		var updatedStr string
		if err := rows.Scan(&e.Key, &e.Title, &e.Content, &updatedStr); err != nil {
			return nil, fmt.Errorf("memory: scan doc: %w", err)
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			e.UpdatedAt = t
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: iterate docs: %w", err)
	}
	return out, nil
}

// buildFTSQuery turns arbitrary user text into safe quoted FTS5 OR terms.
func buildFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	terms := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.Trim(f, `"'`+"`.,;:!?()[]{}<>")
		clean = strings.ReplaceAll(clean, `"`, `""`)
		if clean != "" {
			terms = append(terms, `"`+clean+`"`)
		}
	}
	return strings.Join(terms, " OR ")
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
	ts := cursor.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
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

func (s *SQLiteStore) MarkEventSeen(ctx context.Context, endpointID, eventID string) (bool, error) {
	if eventID == "" {
		return true, nil
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO event_dedup (endpoint_id, event_id, seen_at) VALUES (?, ?, ?)`,
		endpointID, eventID, time.Now().UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return false, fmt.Errorf("memory: mark event seen: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("memory: rows affected: %w", err)
	}
	return n > 0, nil
}

func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}
