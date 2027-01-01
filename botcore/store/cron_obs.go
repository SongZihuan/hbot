package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// cronSource 是定时唤醒事件写入统一待办队列时的 source 标识。
	cronSource = "cron"
	// eventCronWakeup 是定时唤醒事件的事件名。
	eventCronWakeup = "cron.wakeup"
)

// cronEventID 返回某条定时触发事件写入统一待办队列时的去重事件 ID。
//
// 包含存储层单调序号 Seq，保证同一条定时到点只产生一条待办，
// 且同一逻辑 ID 在触发或取消后重新调度时不会被旧记录去重吞掉。
func cronEventID(entry storecontract.CronEntry) string {
	return fmt.Sprintf("cron-%d-%s", entry.Seq, entry.ID)
}

// cronTodoObservation 把一条已触发的 [storecontract.CronEntry] 构造为写入统一待办队列的 [storecontract.ObservationRecord]。
func cronTodoObservation(entry storecontract.CronEntry) storecontract.ObservationRecord {
	text := strings.TrimSpace(entry.Reason)
	if text == "" {
		text = fmt.Sprintf("cron %s wakeup", entry.ID)
	}
	payloadMap := map[string]any{
		"cron_id": entry.ID,
		"fire_at": entry.FireAt.UTC().Format(time.RFC3339),
		"text":    text,
	}
	if entry.TodoID != "" {
		payloadMap["todo_id"] = entry.TodoID
	}
	if len(entry.Payload) > 0 {
		var extra any
		if json.Unmarshal(entry.Payload, &extra) == nil {
			payloadMap["payload"] = extra
		}
	}
	raw, _ := json.Marshal(payloadMap)
	ts := entry.FiredAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return storecontract.ObservationRecord{
		EndpointID: cronSource,
		EventID:    cronEventID(entry),
		EventName:  eventCronWakeup,
		Text:       text,
		RawData:    raw,
		Timestamp:  ts.UTC(),
	}
}

// insertCronTodoTx 在事务内以 (cron, cronEventID) 幂等键将到点定时写入统一 todos 表。
func insertCronTodoTx(ctx context.Context, tx *sql.Tx, entry storecontract.CronEntry) (bool, error) {
	obs := cronTodoObservation(entry)
	id, err := nextTodoIDTx(ctx, tx)
	if err != nil {
		return false, err
	}
	title, detail := observationTitleAndDetail(obs)
	nowStr := obs.Timestamp.UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO todos
		 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		id, title, detail, obs.EndpointID, obs.EventName, obs.EventID,
		string(storecontract.TodoPending), nowStr, nowStr,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert cron todo %q: %w", entry.ID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cron todo rows affected: %w", err)
	}
	return affected > 0, nil
}
