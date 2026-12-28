package state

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

	"github.com/SongZihuan/hbot/botcore/internal/core"
	_ "modernc.org/sqlite"
)

const (
	// manifestFileName 是轻状态包清单文件名。
	manifestFileName = "manifest.json"
	// stateDBFileName 是轻状态包 SQLite 数据库文件名。
	stateDBFileName = "state.db"
	// memoryDirName 是给 notes 模块存放 Markdown 笔记的目录名，本包只负责创建。
	memoryDirName = "memory"
	// schemaVersion 是当前 state.db 的 schema 版本。
	schemaVersion = 2
)

// Manifest 描述不含凭据的 Bot 轻状态包。
type Manifest struct {
	BotID         string    `json:"bot_id"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SQLiteStore 基于 state.db（WAL 模式）实现 [core.StateStore]。
//
// <dataDir>/memory/ 下的 Markdown 文件由 notes 起步 MCP Server 管理，本类型不读写其中内容。
type SQLiteStore struct {
	botID   string
	dataDir string
	db      *sql.DB
}

// Open 打开（或初始化/迁移）dataDir 下单一主体 Bot 的轻状态包。
//
// 参数：
//   - botID：Bot 标识，写入 manifest。
//   - dataDir：轻状态包目录；会创建 memory/、manifest.json 与 state.db。
func Open(botID, dataDir string) (*SQLiteStore, error) {
	if strings.TrimSpace(botID) == "" {
		return nil, fmt.Errorf("%w: botID is required", core.ErrInvalidConfig)
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: dataDir is required", core.ErrInvalidConfig)
	}
	memDir := filepath.Join(dataDir, memoryDirName)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return nil, fmt.Errorf("state: create dir: %w", err)
	}
	if err := ensureManifest(botID, dataDir); err != nil {
		return nil, err
	}

	dbPath := filepath.Join(dataDir, stateDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("state: open sqlite: %w", err)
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

// ensureManifest 在清单不存在时写入初始 manifest.json。
func ensureManifest(botID, dataDir string) error {
	path := filepath.Join(dataDir, manifestFileName)
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("state: stat manifest: %w", err)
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
		return fmt.Errorf("state: marshal manifest: %w", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("state: write manifest: %w", err)
	}
	return nil
}

// initSchema 设置 WAL 并在需要时创建时间线、Inbox、cursor、Hook 与 Routine 表。
func (s *SQLiteStore) initSchema(ctx context.Context) error {
	pragmas := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
	}
	for _, p := range pragmas {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("state: %s: %w", p, err)
		}
	}

	var ver int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil {
		return fmt.Errorf("state: read user_version: %w", err)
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
			return fmt.Errorf("state: migrate: %w", err)
		}
	}
	return nil
}

// Close 关闭 [SQLiteStore] 持有的数据库连接，并尽量做 WAL checkpoint。
func (s *SQLiteStore) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}
