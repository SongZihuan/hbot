package cron

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// ToolNow 是返回当前时间的内置工具名。
	ToolNow = "cron__now"
	// ToolSchedule 是预约未来定时唤醒的内置工具名。
	ToolSchedule = "cron__schedule"
	// ToolCancel 是取消未触发定时唤醒的内置工具名。
	ToolCancel = "cron__cancel"
	// ToolList 是查询定时唤醒列表的内置工具名。
	ToolList = "cron__list"
)

// ListTools 返回内置 cron__* 工具集说明；超时策略由上层统一补齐为仅允许前台执行。
func (m *Manager) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolNow,
			Description: "Return the current local timestamp and weekday.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        ToolSchedule,
			Description: "Schedule a persisted future wakeup event (provide exactly one of after duration or at RFC3339). Use this to defer future work or set follow-up reminders.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Optional cron ID (overwrites existing pending entry with same ID)"},"after":{"type":"string","description":"Relative Go duration (e.g. 30m, 2h, 5s)"},"at":{"type":"string","description":"Absolute RFC3339 timestamp"},"reason":{"type":"string","description":"Reminder reason surfaced on wakeup"},"payload":{"type":"string","description":"Optional JSON string or text payload"},"todo_id":{"type":"string","description":"Optional todo ID to bind; pending entry is cancelled when that todo is completed or abandoned"}}}`),
		},
		{
			Name:        ToolCancel,
			Description: "Cancel a pending scheduled cron wakeup by ID.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Cron ID to cancel"}},"required":["id"]}`),
		},
		{
			Name:        ToolList,
			Description: "List scheduled cron wakeup entries (default status: pending).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: pending (default), fired, cancelled, or all"}}}`),
		},
	}
}

// Call 执行内置 cron__* 工具调用。
func (m *Manager) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolNow:
		return m.callNow(call), nil
	case ToolSchedule:
		return m.callSchedule(ctx, call), nil
	case ToolCancel:
		return m.callCancel(ctx, call), nil
	case ToolList:
		return m.callList(ctx, call), nil
	default:
		return toolErrResult(call, "unknown cron tool "+call.Name), nil
	}
}

// callNow 处理 cron__now 调用。
func (m *Manager) callNow(call llmcontract.ToolCall) llmcontract.ToolResult {
	now := time.Now()
	return llmcontract.ToolResult{
		ToolCallID: call.ID,
		Name:       call.Name,
		Content:    fmt.Sprintf("%s (%s)", now.Format(time.RFC3339), now.Weekday().String()),
	}
}

// callSchedule 处理 cron__schedule 调用。
func (m *Manager) callSchedule(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID      string `json:"id"`
		After   string `json:"after"`
		At      string `json:"at"`
		Reason  string `json:"reason"`
		Payload string `json:"payload"`
		TodoID  string `json:"todo_id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	fireAt, err := parseFireAt(args.After, args.At, time.Now().UTC())
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	entry, err := m.Schedule(ctx, storecontract.CronScheduleInput{
		ID:      strings.TrimSpace(args.ID),
		FireAt:  fireAt,
		Reason:  strings.TrimSpace(args.Reason),
		Payload: normalizePayload(args.Payload),
		TodoID:  strings.TrimSpace(args.TodoID),
	})
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return toolJSONResult(call, entry)
}

// callCancel 处理 cron__cancel 调用。
func (m *Manager) callCancel(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return toolErrResult(call, "id is required")
	}
	cancelled, err := m.Cancel(ctx, id)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if !cancelled {
		return toolErrResult(call, fmt.Sprintf("cron %q not found or not pending", id))
	}
	return toolJSONResult(call, map[string]any{"id": id, "status": storecontract.CronCancelled})
}

// callList 处理 cron__list 调用；传入 all 或空值按规则过滤。
func (m *Manager) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
		}
	}
	filter := strings.ToLower(strings.TrimSpace(args.Status))
	var status storecontract.CronStatus
	switch filter {
	case "", string(storecontract.CronPending):
		status = storecontract.CronPending
	case "all":
		status = ""
	default:
		status = storecontract.CronStatus(filter)
	}
	items, err := m.store.ListCrons(ctx, status)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if len(items) == 0 {
		return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
	}
	return toolJSONResult(call, items)
}

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造定时工具业务错误结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
