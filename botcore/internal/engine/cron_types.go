package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// cronSource 是定时唤醒事件写入统一待办队列时的 source 标识。
	cronSource = "cron"
	// eventCronWakeup 是定时唤醒事件的事件名。
	eventCronWakeup = "cron.wakeup"
	// deferCronPrefix 是推迟待办所用定时条目 ID 的固定前缀。
	deferCronPrefix = "defer-todo-"
)

// deferTodoInput 封装推迟待办时传给 [cronManager.deferTodo] 的参数。
type deferTodoInput struct {
	// Todo 是待推迟的原始 pending 待办条目。
	Todo storecontract.TodoItem
	// After 是相对时长字符串（例如 30m、2h）。
	After string
	// At 是绝对 RFC3339 时间戳字符串。
	At string
	// Reason 是推迟原因，会在唤醒时作为提示信息返回。
	Reason string
}

// deferCronID 返回某条待办推迟时使用的确定性定时 ID，便于标记失败时撤回或重试时覆盖同一条定时。
func deferCronID(todoID string) string {
	return deferCronPrefix + todoID
}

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

// cronToolJSONResult 将返回值序列化为成功工具结果。
func cronToolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return cronToolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// cronToolErrResult 构造定时工具业务错误结果。
func cronToolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
