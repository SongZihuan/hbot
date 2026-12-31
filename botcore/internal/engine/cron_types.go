package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// cronSource 是定时唤醒事件写入统一待办队列时的 source 标识。
	cronSource = "cron"
	// eventCronWakeup 是定时唤醒事件的事件名。
	eventCronWakeup = "cron.wakeup"
	// deferCronPrefix 是推迟待办所用定时条目 ID 的固定前缀。
	deferCronPrefix = "defer-todo-"
)

// CronStatus 标识定时唤醒条目的生命周期状态。
type CronStatus string

const (
	// CronPending 表示定时条目尚未到点，等待后台协程触发。
	CronPending CronStatus = "pending"
	// CronFired 表示定时条目已到点并已写入统一待办队列。
	CronFired CronStatus = "fired"
	// CronCancelled 表示定时条目已被取消，不会再触发。
	CronCancelled CronStatus = "cancelled"
)

// CronEntry 描述一条持久化的定时唤醒记录。
type CronEntry struct {
	// Seq 是存储层单调递增序号，用于构造唯一唤醒事件 ID 并稳定排序。
	Seq int64 `json:"-"`
	// ID 是定时条目的逻辑标识；同一时刻仅允许存在一条同 ID 的 pending 记录。
	ID string `json:"id"`
	// FireAt 是触发时间（UTC）。
	FireAt time.Time `json:"fire_at"`
	// Reason 是唤醒时展示给模型的提示原因。
	Reason string `json:"reason,omitempty"`
	// Payload 是可选的附加 JSON 载荷。
	Payload json.RawMessage `json:"payload,omitempty"`
	// TodoID 是可选的关联待办 ID；待办办完或放弃时会自动清理仍为 pending 的关联定时。
	TodoID string `json:"todo_id,omitempty"`
	// Status 是当前状态（pending / fired / cancelled）。
	Status CronStatus `json:"status"`
	// FiredAt 是实际触发时间（UTC）；未触发时为零值。
	FiredAt time.Time `json:"fired_at,omitempty"`
	// CreatedAt 是记录创建时间（UTC）。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是记录最近更新时间（UTC）。
	UpdatedAt time.Time `json:"updated_at"`
}

// CronScheduleInput 描述创建或覆盖一条 pending 定时条目的入参。
type CronScheduleInput struct {
	// ID 可选；为空时由存储层生成递增编号，指定时若已有同 ID 的 pending 记录则就地更新。
	ID string
	// FireAt 是目标触发时间（UTC）；必填。
	FireAt time.Time
	// Reason 是唤醒原因说明。
	Reason string
	// Payload 是可选的附加 JSON 载荷。
	Payload json.RawMessage
	// TodoID 可选，绑定到某条待办 ID 以便办完或放弃时自动清理。
	TodoID string
	// Now 是创建或更新时间；零值时由存储层填充当前 UTC 时间。
	Now time.Time
}

// CronFireResult 汇总一次到点扫描的结果。
type CronFireResult struct {
	// Fired 是本次事务内从 pending 推进为 fired 的全部定时条目。
	Fired []CronEntry
	// NewlyNotified 是本次新写入统一待办队列的条数。
	NewlyNotified int
	// NextFireAt 是剩余 pending 条目中最早的触发时间；队列为空时为零值。
	NextFireAt time.Time
}

// deferTodoInput 封装推迟待办时传给 [cronManager.deferTodo] 的参数。
type deferTodoInput struct {
	// Todo 是待推迟的原始 pending 待办条目。
	Todo TodoItem
	// After 是相对时长字符串（例如 30m、2h）。
	After string
	// At 是绝对 RFC3339 时间戳字符串。
	At string
	// Reason 是推迟原因，会在唤醒时作为提示信息返回。
	Reason string
}

// cronNoticeSyncer 由可选的定时存储包装器实现，用于在启动时把尚未送达自定义待办存储的到点通知幂等补投。
type cronNoticeSyncer interface {
	SyncCronNotices(ctx context.Context) (newly int, err error)
}

// deferCronID 返回某条待办推迟时使用的确定性定时 ID，便于标记失败时撤回或重试时覆盖同一条定时。
func deferCronID(todoID string) string {
	return deferCronPrefix + todoID
}

// CronEventID 返回某条定时触发事件写入统一待办队列时的去重事件 ID。
//
// 包含存储层单调序号 Seq，保证同一条定时到点只产生一条待办，
// 且同一逻辑 ID 在触发或取消后重新调度时不会被旧记录去重吞掉。
func CronEventID(entry CronEntry) string {
	return fmt.Sprintf("cron-%d-%s", entry.Seq, entry.ID)
}

// CronTodoObservation 把一条已触发的 [CronEntry] 构造为写入统一待办队列的 [Observation]。
func CronTodoObservation(entry CronEntry) Observation {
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
	return Observation{
		EndpointID: cronSource,
		EventID:    CronEventID(entry),
		EventName:  eventCronWakeup,
		Text:       text,
		RawData:    raw,
		Timestamp:  ts.UTC(),
	}
}

// parseCronFireAt 将相对时长 after 或绝对时间戳 at 解析为 UTC 触发时刻。
//
// 参数约束：after 与 at 必须且只能填写一个；after 不允许负数（允许 0），at 须为年份在 1..9999 的 RFC3339/RFC3339Nano 时间。
func parseCronFireAt(after, at string, now time.Time) (time.Time, error) {
	after = strings.TrimSpace(after)
	at = strings.TrimSpace(at)
	if after == "" && at == "" {
		return time.Time{}, errors.New("either 'after' or 'at' is required")
	}
	if after != "" && at != "" {
		return time.Time{}, errors.New("only one of 'after' or 'at' may be provided")
	}
	if at != "" {
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid RFC3339 'at': %w", err)
		}
		if y := t.Year(); y < 1 || y > 9999 {
			return time.Time{}, fmt.Errorf("invalid 'at' year %d: must be in 1..9999", y)
		}
		return t.UTC(), nil
	}
	d, err := time.ParseDuration(after)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid duration 'after': %w", err)
	}
	if d < 0 {
		return time.Time{}, errors.New("invalid duration 'after': must be >= 0")
	}
	return now.UTC().Add(d), nil
}

// normalizeCronPayload 把可选字符串载荷规范化为合法的 JSON 片段。
func normalizeCronPayload(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	encoded, err := json.Marshal(trimmed)
	if err != nil {
		return nil
	}
	return encoded
}
