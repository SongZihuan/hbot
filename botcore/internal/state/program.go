package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// PutProgram 保存或更新一份 Starlark 编排程序，并递增版本号。
//
// 返回值：
//   - version：写入后的新版本号（首次写入为 1，后续冲突更新自增）。
func (s *SQLiteStore) PutProgram(ctx context.Context, name, source string) (version int, err error) {
	if strings.TrimSpace(name) == "" {
		return 0, fmt.Errorf("%w: program name is required", engine.ErrInvalidConfig)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err = s.db.QueryRowContext(ctx,
		`INSERT INTO programs (name, source, version, updated_at)
		 VALUES (?, ?, 1, ?)
		 ON CONFLICT(name) DO UPDATE SET
			source=excluded.source,
			version=programs.version + 1,
			updated_at=excluded.updated_at
		 RETURNING version`,
		name, source, now,
	).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("state: put program: %w", err)
	}
	return version, nil
}

// GetProgram 按名称读取 Starlark 编排程序。
//
// 返回值：
//   - 已有记录：返回对应的 [engine.ProgramRecord]。
//   - 记录不存在：返回 nil, nil。
func (s *SQLiteStore) GetProgram(ctx context.Context, name string) (*engine.ProgramRecord, error) {
	var rec engine.ProgramRecord
	var updatedStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT name, source, version, updated_at FROM programs WHERE name = ?`, name,
	).Scan(&rec.Name, &rec.Source, &rec.Version, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: get program: %w", err)
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		rec.UpdatedAt = t
	}
	return &rec, nil
}

// DeleteProgram 按名称删除 Starlark 编排程序。
func (s *SQLiteStore) DeleteProgram(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM programs WHERE name = ?`, name); err != nil {
		return fmt.Errorf("state: delete program: %w", err)
	}
	return nil
}
