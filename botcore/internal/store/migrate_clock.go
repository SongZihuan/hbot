package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// legacyClockFileName 是旧版独立 clock 模块持久化闹钟与事件历史的文件名。
const legacyClockFileName = "clock.json"

// legacyClockState 描述旧版 clock.json 的顶层结构。
type legacyClockState struct {
	// NextEventSeq 是旧版事件单调序号。
	NextEventSeq uint64 `json:"next_event_seq"`
	// NextAlarmSeq 是旧版闹钟单调序号。
	NextAlarmSeq uint64 `json:"next_alarm_seq"`
	// Alarms 按闹钟 ID 保存未触发的未来闹钟。
	Alarms map[string]legacyClockAlarm `json:"alarms"`
	// FiredEvents 按触发顺序保存近期已触发事件历史。
	FiredEvents []legacyClockFiredEvent `json:"fired_events"`
}

// legacyClockAlarm 描述旧版 clock.json 中的单条未触发闹钟。
type legacyClockAlarm struct {
	// ID 是旧版闹钟 ID。
	ID string `json:"id"`
	// FireAt 是触发时间。
	FireAt time.Time `json:"fire_at"`
	// Reason 是提醒原因。
	Reason string `json:"reason,omitempty"`
	// Payload 是可选附加 JSON 载荷。
	Payload json.RawMessage `json:"payload,omitempty"`
}

// legacyClockFiredEvent 描述旧版 clock.json 中的单条已触发事件。
type legacyClockFiredEvent struct {
	// EventID 是旧版事件唯一 ID。
	EventID string `json:"eventId"`
	// EventName 是旧版事件类型名。
	EventName string `json:"eventName,omitempty"`
	// Cursor 是旧版单调十进制游标。
	Cursor string `json:"cursor"`
	// Timestamp 是触发时间。
	Timestamp time.Time `json:"timestamp"`
	// Data 是事件原始 JSON 载荷。
	Data json.RawMessage `json:"data,omitempty"`
}

// migrateLegacyClockTx 在 schema 升级到 v6 的同一事务内迁移旧版 clock.json。
//
// 原 clock.json 文件保留作备份；未触发闹钟迁入 cron_jobs，尚未被旧游标消费的已触发事件幂等迁入 todos。
func (s *Store) migrateLegacyClockTx(ctx context.Context, tx *sql.Tx) error {
	path := filepath.Join(s.dataDir, legacyClockFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: read legacy %s: %w", legacyClockFileName, err)
	}
	var st legacyClockState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("store: decode legacy %s: %w", legacyClockFileName, err)
	}
	now := time.Now().UTC()
	if err := migrateLegacyAlarmsTx(ctx, tx, st.Alarms, now); err != nil {
		return err
	}
	return migrateLegacyClockEventsTx(ctx, tx, st.FiredEvents, now)
}

// migrateLegacyAlarmsTx 把旧版未触发闹钟按触发时间升序迁入 cron_jobs 表。
func migrateLegacyAlarmsTx(ctx context.Context, tx *sql.Tx, alarms map[string]legacyClockAlarm, now time.Time) error {
	if len(alarms) == 0 {
		return nil
	}
	items := sortedLegacyAlarms(alarms)
	nowStr := formatCronTime(now)
	for _, alarm := range items {
		fireAt := alarm.FireAt
		if fireAt.IsZero() {
			fireAt = now
		}
		todoID := ""
		if strings.HasPrefix(alarm.ID, deferCronPrefix) {
			todoID = strings.TrimPrefix(alarm.ID, deferCronPrefix)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO cron_jobs
			 (id, fire_at, reason, payload, todo_id, status, fired_at, created_at, updated_at, notice_forwarded)
			 VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, 0)`,
			alarm.ID, formatCronTime(fireAt), alarm.Reason, string(alarm.Payload),
			todoID, string(engine.CronPending), nowStr, nowStr,
		); err != nil {
			return fmt.Errorf("store: migrate legacy clock alarm %q: %w", alarm.ID, err)
		}
	}
	return nil
}

// sortedLegacyAlarms 补全空 ID 并按 FireAt 升序、ID 升序排列旧闹钟。
func sortedLegacyAlarms(alarms map[string]legacyClockAlarm) []legacyClockAlarm {
	out := make([]legacyClockAlarm, 0, len(alarms))
	for key, alarm := range alarms {
		if strings.TrimSpace(alarm.ID) == "" {
			alarm.ID = strings.TrimSpace(key)
		}
		if alarm.ID == "" {
			continue
		}
		out = append(out, alarm)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FireAt.Equal(out[j].FireAt) {
			return out[i].FireAt.Before(out[j].FireAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// migrateLegacyClockEventsTx 迁移尚未进入 todos 的旧 clock.wakeup 已触发事件，并推进旧游标避免重复。
func migrateLegacyClockEventsTx(ctx context.Context, tx *sql.Tx, events []legacyClockFiredEvent, now time.Time) error {
	if len(events) == 0 {
		return nil
	}
	savedCursor, err := loadLegacyClockCursorTx(ctx, tx)
	if err != nil {
		return err
	}
	sorted := sortedLegacyClockEvents(events)
	maxCursor := savedCursor
	for _, ev := range sorted {
		curNum, curOK := parseUintCursor(ev.Cursor)
		if curOK && savedCursor > 0 && curNum <= savedCursor {
			continue
		}
		evName := strings.TrimSpace(ev.EventName)
		if evName == "" {
			evName = "clock.wakeup"
		}
		text := extractLegacyClockText(ev.Data, evName)
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = now
		}
		id, err := nextTodoIDTx(ctx, tx)
		if err != nil {
			return err
		}
		title, detail := observationTitleAndDetail(engine.Observation{
			EndpointID: "clock",
			EventID:    ev.EventID,
			EventName:  evName,
			Text:       text,
			RawData:    ev.Data,
			Timestamp:  ts,
		})
		tsStr := ts.UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO todos
			 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
			 VALUES (?, ?, ?, 'clock', ?, ?, ?, '', ?, ?)`,
			id, title, detail, evName, ev.EventID, string(engine.TodoPending), tsStr, tsStr,
		); err != nil {
			return fmt.Errorf("store: migrate legacy clock event %q: %w", ev.EventID, err)
		}
		if curOK && curNum > maxCursor {
			maxCursor = curNum
		}
	}
	if maxCursor > savedCursor {
		if err := upsertCursorTx(ctx, tx, engine.CursorRecord{
			EndpointID: "clock",
			EventName:  "clock.wakeup",
			Cursor:     strconv.FormatUint(maxCursor, 10),
			UpdatedAt:  now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// loadLegacyClockCursorTx 在事务内读取旧 clock.wakeup 游标数值；不存在时返回 0。
func loadLegacyClockCursorTx(ctx context.Context, tx *sql.Tx) (uint64, error) {
	var raw string
	err := tx.QueryRowContext(ctx,
		`SELECT cursor FROM event_cursors WHERE endpoint_id = 'clock' AND event_name = 'clock.wakeup'`,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: read legacy clock cursor: %w", err)
	}
	val, _ := parseUintCursor(raw)
	return val, nil
}

// sortedLegacyClockEvents 按数字游标升序、事件 ID 升序排列旧已触发事件。
func sortedLegacyClockEvents(events []legacyClockFiredEvent) []legacyClockFiredEvent {
	out := append([]legacyClockFiredEvent(nil), events...)
	sort.Slice(out, func(i, j int) bool {
		ci, oki := parseUintCursor(out[i].Cursor)
		cj, okj := parseUintCursor(out[j].Cursor)
		if oki && okj && ci != cj {
			return ci < cj
		}
		return out[i].EventID < out[j].EventID
	})
	return out
}

// parseUintCursor 将十进制字符串游标解析为 uint64。
func parseUintCursor(raw string) (uint64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// extractLegacyClockText 从旧版 clock.wakeup 事件载荷中提取 text 字段；缺失时回退 fallback。
func extractLegacyClockText(data json.RawMessage, fallback string) string {
	if len(data) == 0 {
		return fallback
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &payload); err == nil && strings.TrimSpace(payload.Text) != "" {
		return strings.TrimSpace(payload.Text)
	}
	return fallback
}
