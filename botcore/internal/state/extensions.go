package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	_ "modernc.org/sqlite"
)

// PutHook 写入或更新一条生命周期 Hook。
func (s *SQLiteStore) PutHook(ctx context.Context, h core.HookSpec) error {
	if strings.TrimSpace(h.ID) == "" {
		return fmt.Errorf("%w: hook id is required", core.ErrInvalidConfig)
	}
	if !h.Slot.Valid() {
		return fmt.Errorf("%w: invalid hook slot %q", core.ErrInvalidConfig, h.Slot)
	}
	if strings.TrimSpace(h.Tool) == "" {
		return fmt.Errorf("%w: hook tool is required", core.ErrInvalidConfig)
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
		return fmt.Errorf("state: put hook: %w", err)
	}
	return nil
}

// DeleteHook 按 ID 删除生命周期 Hook。
func (s *SQLiteStore) DeleteHook(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM hooks WHERE id = ?`, id); err != nil {
		return fmt.Errorf("state: delete hook: %w", err)
	}
	return nil
}

// ListHooks 列出 Hook；slot 为空时返回全部，并按槽位、顺序、ID 排序。
func (s *SQLiteStore) ListHooks(ctx context.Context, slot core.HookSlot) ([]core.HookSpec, error) {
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
		return nil, fmt.Errorf("state: list hooks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []core.HookSpec
	for rows.Next() {
		var h core.HookSpec
		var slotStr, argsStr, updatedStr string
		if err := rows.Scan(&h.ID, &slotStr, &h.Tool, &argsStr, &h.Order, &h.TimeoutMs, &h.MaxBytes, &updatedStr); err != nil {
			return nil, fmt.Errorf("state: scan hook: %w", err)
		}
		h.Slot = core.HookSlot(slotStr)
		if argsStr != "" {
			h.ArgsTemplate = json.RawMessage(argsStr)
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			h.UpdatedAt = t
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: iterate hooks: %w", err)
	}
	return out, nil
}

// PutRoutine 写入或更新一条 Routine 定义。
func (s *SQLiteStore) PutRoutine(ctx context.Context, r core.RoutineSpec) error {
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("%w: routine name is required", core.ErrInvalidConfig)
	}
	schema := "{}"
	if len(r.InputSchema) > 0 {
		schema = string(r.InputSchema)
	}
	stepsRaw, err := json.Marshal(r.Steps)
	if err != nil {
		return fmt.Errorf("state: marshal routine steps: %w", err)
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
		return fmt.Errorf("state: put routine: %w", err)
	}
	return nil
}

// DeleteRoutine 按名称删除 Routine。
func (s *SQLiteStore) DeleteRoutine(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM routines WHERE name = ?`, name); err != nil {
		return fmt.Errorf("state: delete routine: %w", err)
	}
	return nil
}

// ListRoutines 按名称排序返回全部 Routine。
func (s *SQLiteStore) ListRoutines(ctx context.Context) ([]core.RoutineSpec, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, description, input_schema, steps_json, output_template, updated_at
		 FROM routines ORDER BY name ASC`)
	if err != nil {
		return nil, fmt.Errorf("state: list routines: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []core.RoutineSpec
	for rows.Next() {
		var r core.RoutineSpec
		var schemaStr, stepsStr, updatedStr string
		if err := rows.Scan(&r.Name, &r.Description, &schemaStr, &stepsStr, &r.OutputTemplate, &updatedStr); err != nil {
			return nil, fmt.Errorf("state: scan routine: %w", err)
		}
		if schemaStr != "" {
			r.InputSchema = json.RawMessage(schemaStr)
		}
		if stepsStr != "" {
			if err := json.Unmarshal([]byte(stepsStr), &r.Steps); err != nil {
				return nil, fmt.Errorf("state: unmarshal routine steps: %w", err)
			}
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			r.UpdatedAt = t
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: iterate routines: %w", err)
	}
	return out, nil
}
