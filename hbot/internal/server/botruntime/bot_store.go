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

// desiredState 表示数据库中记录的用户期望启停状态。
type desiredState string

const (
	// desiredStateStopped 表示用户期望该 Bot 保持停止（push 新 Bot 的默认状态）。
	desiredStateStopped desiredState = "stopped"
	// desiredStateRunning 表示用户期望该 Bot 处于运行状态（服务启动时自动恢复）。
	desiredStateRunning desiredState = "running"
)

const (
	// botStateDBFileName 是每个 Bot 轻状态包内 SQLite 数据库的文件名。
	botStateDBFileName = "state.db"
	// botDefinitionsSchema 创建持久化 Bot 定义（保留 ${secret.名称} 原文）及期望启停状态的表。
	botDefinitionsSchema = `CREATE TABLE IF NOT EXISTS bot_definitions (
		id TEXT PRIMARY KEY,
		definition_yaml TEXT NOT NULL,
		desired_state TEXT NOT NULL DEFAULT 'stopped',
		updated_at TEXT NOT NULL
	)`
)

// botRecord 汇总单个 Bot 从 `state.db` 读取的配置定义与期望启停状态。
type botRecord struct {
	// cfg 是已校验的 Bot 配置定义（仅保留 `${secret.名称}` 原文）。
	cfg config.BotConfig
	// desired 是用户期望的启停状态。
	desired desiredState
}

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
// 新 Bot 默认记为 [desiredStateStopped]；已存在 Bot 更新定义时保留原有 `desired_state`。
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
		`INSERT INTO bot_definitions(id, definition_yaml, desired_state, updated_at) VALUES(?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET definition_yaml = excluded.definition_yaml, updated_at = excluded.updated_at`,
		bc.ID, string(raw), string(desiredStateStopped), now,
	); err != nil {
		return fmt.Errorf("botruntime: save bot definition %q: %w", bc.ID, err)
	}
	_, _ = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := db.Close(); err != nil {
		return fmt.Errorf("botruntime: close state.db %s: %w", path, err)
	}
	return chmodSQLiteFiles(path)
}

// setBotDesiredState 更新指定 Bot 在 `state.db` 中记录的期望启停状态。
func setBotDesiredState(homeDir, botID string, state desiredState) error {
	if err := config.ValidateBotID(botID); err != nil {
		return err
	}
	path := botStateDBPath(homeDir, botID)
	db, err := openBotStateDB(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := db.Exec(
		`UPDATE bot_definitions SET desired_state = ?, updated_at = ? WHERE id = ?`,
		string(state), now, botID,
	)
	if err != nil {
		return fmt.Errorf("botruntime: update desired_state for %q: %w", botID, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("botruntime: inspect rows affected for %q: %w", botID, err)
	}
	if rows == 0 {
		return fmt.Errorf("botruntime: unknown bot %q", botID)
	}
	_, _ = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := db.Close(); err != nil {
		return fmt.Errorf("botruntime: close state.db %s: %w", path, err)
	}
	return chmodSQLiteFiles(path)
}

// loadBotRecord 从指定 Bot 的 `state.db` 读取并严格校验其定义与期望启停状态。
func loadBotRecord(homeDir, botID string) (rec botRecord, found bool, err error) {
	if err := config.ValidateBotID(botID); err != nil {
		return botRecord{}, false, err
	}
	return loadBotRecordFromPath(botStateDBPath(homeDir, botID), botID)
}

// loadBotRecordFromPath 从指定路径的 SQLite 文件读取并校验 Bot 定义与期望启停状态。
//
// 返回值：
//   - found == false 且 err == nil：数据库或 `bot_definitions` 行不存在。
//   - found == true 且 err == nil：成功读取并校验通过。
func loadBotRecordFromPath(path, botID string) (rec botRecord, found bool, err error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return botRecord{}, false, nil
	} else if err != nil {
		return botRecord{}, false, fmt.Errorf("botruntime: stat %s: %w", path, err)
	}
	db, err := openBotStateDB(path)
	if err != nil {
		return botRecord{}, false, err
	}
	defer func() { _ = db.Close() }()

	exists, err := hasBotDefinitionsTable(db)
	if err != nil || !exists {
		return botRecord{}, false, err
	}
	var rowID, raw, stateStr string
	err = db.QueryRow(`SELECT id, definition_yaml, desired_state FROM bot_definitions LIMIT 1`).Scan(&rowID, &raw, &stateStr)
	if errors.Is(err, sql.ErrNoRows) {
		return botRecord{}, false, nil
	}
	if err != nil {
		return botRecord{}, false, fmt.Errorf("botruntime: query bot definition %q: %w", botID, err)
	}
	if rowID != botID {
		return botRecord{}, false, fmt.Errorf("botruntime: bot definition id %q does not match directory %q", rowID, botID)
	}
	desired, err := parseDesiredState(stateStr)
	if err != nil {
		return botRecord{}, false, fmt.Errorf("botruntime: bot %q: %w", botID, err)
	}
	parsed, err := config.ParseBotYAML([]byte(raw), botID)
	if err != nil {
		return botRecord{}, false, err
	}
	return botRecord{cfg: parsed, desired: desired}, true, nil
}

// parseDesiredState 校验数据库中的期望启停状态取值。
func parseDesiredState(raw string) (desiredState, error) {
	switch desiredState(raw) {
	case desiredStateStopped:
		return desiredStateStopped, nil
	case desiredStateRunning:
		return desiredStateRunning, nil
	default:
		return "", fmt.Errorf("invalid desired_state %q", raw)
	}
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

// scanBotDefinitions 扫描 `<homeDir>/bots/*/state.db` 加载全部已保存的 Bot 定义与期望状态。
//
// 单个 Bot 定义损坏时只记入 errs，不阻止服务端或其他正常 Bot 启动。
func scanBotDefinitions(homeDir string) ([]botRecord, map[string]string, error) {
	botsDir := filepath.Join(homeDir, "bots")
	entries, err := os.ReadDir(botsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, make(map[string]string), nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("botruntime: read %s: %w", botsDir, err)
	}
	var recs []botRecord
	errs := make(map[string]string)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		id := ent.Name()
		rec, found, loadErr := loadBotRecord(homeDir, id)
		if loadErr != nil {
			errs[id] = loadErr.Error()
			continue
		}
		if found {
			recs = append(recs, rec)
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].cfg.ID < recs[j].cfg.ID })
	return recs, errs, nil
}
