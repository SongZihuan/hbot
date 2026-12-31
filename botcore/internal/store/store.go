package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	_ "modernc.org/sqlite"
)

const (
	// manifestFileName 是轻状态包清单文件名。
	manifestFileName = "manifest.json"
	// stateDBFileName 是轻状态包 SQLite 数据库文件名。
	stateDBFileName = "state.db"
	// memoryDirName 是长期记忆 Markdown 文档目录名。
	memoryDirName = "memory"
	// todoFileName 是持久化待办任务卡片文件名。
	todoFileName = "todo.json"
	// schemaVersion 是当前 state.db 的 schema 版本。
	schemaVersion = 3
)

// Manifest 描述不含凭据的 Bot 轻状态包。
type Manifest struct {
	// BotID 是所属 Bot 标识。
	BotID string `json:"bot_id"`
	// SchemaVersion 是 state.db schema 版本。
	SchemaVersion int `json:"schema_version"`
	// CreatedAt 是首次创建时间。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是最近更新时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// Store 统一持久化单个 Bot 的轻状态包（SQLite + memory/ Markdown + todo.json）。
//
// 同时实现 [engine.Store]、[engine.CursorReader]、[engine.MemoryStore] 与 [engine.TodoStore]。
type Store struct {
	// botID 是当前 Bot 标识。
	botID string
	// dataDir 是轻状态包目录路径。
	dataDir string
	// memDir 是长期记忆 Markdown 文件目录路径。
	memDir string
	// todoPath 是 todo.json 文件路径。
	todoPath string
	// db 是底层 SQLite 连接句柄。
	db *sql.DB

	// memMu 串行化记忆文档的写入、编辑、追加和删除，避免并发读改写丢失更新。
	memMu sync.Mutex
	// todoMu 保护内存中 todoState 的并发读写与原子落盘。
	todoMu sync.Mutex
	// todoState 是 todo.json 对应的内存镜像。
	todoState todoFileState
}

// Open 打开（或初始化）dataDir 下单一主体 Bot 的轻状态包。
//
// 参数：
//   - botID：Bot 标识，写入 manifest。
//   - dataDir：轻状态包目录；会创建 memory/、manifest.json 与 state.db，并按需读取 todo.json。
func Open(botID, dataDir string) (*Store, error) {
	if strings.TrimSpace(botID) == "" {
		return nil, fmt.Errorf("%w: store botID is required", engine.ErrInvalidConfig)
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: store dataDir is required", engine.ErrInvalidConfig)
	}
	memDir := filepath.Join(dataDir, memoryDirName)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create memory dir: %w", err)
	}
	if err := ensureManifest(botID, dataDir); err != nil {
		return nil, err
	}

	dbPath := filepath.Join(dataDir, stateDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	s := &Store{
		botID:     botID,
		dataDir:   dataDir,
		memDir:    memDir,
		todoPath:  filepath.Join(dataDir, todoFileName),
		db:        db,
		todoState: todoFileState{Items: make(map[string]engine.TodoItem)},
	}
	if err := s.initSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.loadTodos(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// ensureManifest 在清单不存在时写入初始 manifest.json。
func ensureManifest(botID, dataDir string) error {
	path := filepath.Join(dataDir, manifestFileName)
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: stat manifest: %w", err)
	}
	now := time.Now().UTC()
	m := Manifest{BotID: botID, SchemaVersion: schemaVersion, CreatedAt: now, UpdatedAt: now}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("store: marshal manifest: %w", err)
	}
	if err := atomicWriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("store: write manifest: %w", err)
	}
	return nil
}

// initSchema 设置 WAL 并以幂等方式创建所需表结构。
func (s *Store) initSchema(ctx context.Context) error {
	pragmas := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
	}
	for _, p := range pragmas {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("store: %s: %w", p, err)
		}
	}

	var ver int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil {
		return fmt.Errorf("store: read user_version: %w", err)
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
		fmt.Sprintf(`PRAGMA user_version=%d`, schemaVersion),
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}
	return nil
}

// Close 关闭 [Store] 持有的数据库连接，并尽量做 WAL checkpoint。
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}

// atomicWriteFile 先写同目录临时文件再 rename 覆盖目标路径，保证写入原子性。
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
