package botruntime

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	_ "modernc.org/sqlite" // 注册纯 Go SQLite 驱动，复用现有 state.db 存储 Bot 定义。
)

const (
	// botStateDBFileName 是每个 Bot 轻状态包内 SQLite 数据库的文件名。
	botStateDBFileName = "state.db"
	// botDefinitionsSchema 创建持久化 Bot 定义（保留 ${secret.名称} 原文）的表。
	botDefinitionsSchema = `CREATE TABLE IF NOT EXISTS bot_definitions (
		id TEXT PRIMARY KEY,
		definition_yaml TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`
)

// botStateDBPath 返回指定 Bot 的 `state.db` 路径。
func botStateDBPath(homeDir, botID string) string {
	return filepath.Join(homeDir, "bots", botID, botStateDBFileName)
}

// openBotStateDB 打开指定路径的 SQLite `state.db`，配置单连接、busy_timeout 与 WAL。
func openBotStateDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("botruntime: open state.db %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("botruntime: %s on %s: %w", pragma, path, err)
		}
	}
	return db, nil
}

// chmodSQLiteFiles 将数据库及其 WAL/SHM 附属文件权限收紧为 0600。
func chmodSQLiteFiles(path string) error {
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(candidate, 0o600); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("botruntime: chmod %s: %w", candidate, err)
		}
	}
	return nil
}

// removeSQLiteSidecars 删除旧的 WAL/SHM 附属文件，避免导入新 state.db 时误回放旧日志。
func removeSQLiteSidecars(path string) error {
	for _, candidate := range []string{path + "-wal", path + "-shm"} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("botruntime: remove %s: %w", candidate, err)
		}
	}
	return nil
}

// hasBotDefinitionsTable 检查 state.db 中是否已创建 `bot_definitions` 表。
func hasBotDefinitionsTable(db *sql.DB) (bool, error) {
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'bot_definitions' LIMIT 1`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("botruntime: inspect sqlite_master: %w", err)
	}
	return true, nil
}

// saveBotDefinition 将已校验的 Bot 定义（保留 `${secret.名称}` 引用原文）写入其 `state.db`。
//
// 写入后会执行 WAL checkpoint 并收紧文件权限，确保 `state.db` 单独导出即可携带完整定义。
func saveBotDefinition(homeDir string, bc config.BotConfig) error {
	if err := config.ValidateBotID(bc.ID); err != nil {
		return err
	}
	raw, err := config.MarshalBotYAML(bc)
	if err != nil {
		return err
	}
	dir := filepath.Join(homeDir, "bots", bc.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("botruntime: create bot dir %s: %w", dir, err)
	}
	path := botStateDBPath(homeDir, bc.ID)
	db, err := openBotStateDB(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if _, err := db.Exec(botDefinitionsSchema); err != nil {
		return fmt.Errorf("botruntime: create bot_definitions table: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(
		`INSERT INTO bot_definitions(id, definition_yaml, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET definition_yaml = excluded.definition_yaml, updated_at = excluded.updated_at`,
		bc.ID, string(raw), now,
	); err != nil {
		return fmt.Errorf("botruntime: save bot definition %q: %w", bc.ID, err)
	}
	_, _ = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := db.Close(); err != nil {
		return fmt.Errorf("botruntime: close state.db %s: %w", path, err)
	}
	return chmodSQLiteFiles(path)
}

// loadBotDefinition 从指定 Bot 的 `state.db` 读取并严格校验其定义。
//
// 返回值：
//   - found == false 且 err == nil：数据库或 `bot_definitions` 行不存在。
//   - found == true 且 err == nil：成功读取并校验通过。
func loadBotDefinition(homeDir, botID string) (bc config.BotConfig, found bool, err error) {
	if err := config.ValidateBotID(botID); err != nil {
		return config.BotConfig{}, false, err
	}
	path := botStateDBPath(homeDir, botID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return config.BotConfig{}, false, nil
	} else if err != nil {
		return config.BotConfig{}, false, fmt.Errorf("botruntime: stat %s: %w", path, err)
	}
	db, err := openBotStateDB(path)
	if err != nil {
		return config.BotConfig{}, false, err
	}
	defer func() { _ = db.Close() }()

	exists, err := hasBotDefinitionsTable(db)
	if err != nil || !exists {
		return config.BotConfig{}, false, err
	}
	var rowID, raw string
	err = db.QueryRow(`SELECT id, definition_yaml FROM bot_definitions LIMIT 1`).Scan(&rowID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return config.BotConfig{}, false, nil
	}
	if err != nil {
		return config.BotConfig{}, false, fmt.Errorf("botruntime: query bot definition %q: %w", botID, err)
	}
	if rowID != botID {
		return config.BotConfig{}, false, fmt.Errorf("botruntime: bot definition id %q does not match directory %q", rowID, botID)
	}
	parsed, err := config.ParseBotYAML([]byte(raw), botID)
	if err != nil {
		return config.BotConfig{}, false, err
	}
	return parsed, true, nil
}

// deleteBotDefinition 删除指定 Bot `state.db` 中的定义行，保留其余运行时表与记忆文件。
func deleteBotDefinition(homeDir, botID string) error {
	if err := config.ValidateBotID(botID); err != nil {
		return err
	}
	path := botStateDBPath(homeDir, botID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("botruntime: stat %s: %w", path, err)
	}
	db, err := openBotStateDB(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	exists, err := hasBotDefinitionsTable(db)
	if err != nil || !exists {
		return err
	}
	if _, err := db.Exec(`DELETE FROM bot_definitions WHERE id = ?`, botID); err != nil {
		return fmt.Errorf("botruntime: delete bot definition %q: %w", botID, err)
	}
	_, _ = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := db.Close(); err != nil {
		return fmt.Errorf("botruntime: close state.db %s: %w", path, err)
	}
	return chmodSQLiteFiles(path)
}

// hasBotDefinition 报告指定 Bot 的 `state.db` 中是否存在定义记录。
func hasBotDefinition(homeDir, botID string) bool {
	if config.ValidateBotID(botID) != nil {
		return false
	}
	path := botStateDBPath(homeDir, botID)
	if _, err := os.Stat(path); err != nil {
		return false
	}
	db, err := openBotStateDB(path)
	if err != nil {
		return false
	}
	defer func() { _ = db.Close() }()

	exists, err := hasBotDefinitionsTable(db)
	if err != nil || !exists {
		return false
	}
	var one int
	return db.QueryRow(`SELECT 1 FROM bot_definitions WHERE id = ? LIMIT 1`, botID).Scan(&one) == nil
}

// scanBotDefinitions 扫描 `<homeDir>/bots/*/state.db` 加载全部已保存的 Bot 定义。
//
// 单个 Bot 定义损坏时只记入 errs，不阻止服务端或其他正常 Bot 启动。
func scanBotDefinitions(homeDir string) ([]config.BotConfig, map[string]string, error) {
	botsDir := filepath.Join(homeDir, "bots")
	entries, err := os.ReadDir(botsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, make(map[string]string), nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("botruntime: read %s: %w", botsDir, err)
	}
	var cfgs []config.BotConfig
	errs := make(map[string]string)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		id := ent.Name()
		bc, found, loadErr := loadBotDefinition(homeDir, id)
		if loadErr != nil {
			errs[id] = loadErr.Error()
			continue
		}
		if found {
			cfgs = append(cfgs, bc)
		}
	}
	sort.Slice(cfgs, func(i, j int) bool { return cfgs[i].ID < cfgs[j].ID })
	return cfgs, errs, nil
}
