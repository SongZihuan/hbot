package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// defaultCronCancelTimeout 是撤回推迟定时的默认兜底超时时长。
	defaultCronCancelTimeout = 2 * time.Minute
	// defaultCronRetryBackoff 是到点扫描失败后的默认重试等待时长。
	defaultCronRetryBackoff = time.Second
)

// cronOptions 配置 [cronManager] 的超时、退避与外部通知通道。
type cronOptions struct {
	// cancelTimeout 是撤回推迟定时时的兜底超时时长；<=0 时默认 2 分钟。
	cancelTimeout time.Duration
	// retryBackoff 是到点扫描失败后的重试等待时长；<=0 时默认 1 秒。
	retryBackoff time.Duration
	// wakeCh 可选；到点写入新待办后非阻塞投递唤醒信号。
	wakeCh chan<- struct{}
	// events 可选；记录后台到点触发的 cron_fire 事件。
	events llmcontract.EventSink
	// logger 是结构化日志器；为空时使用 slog.Default。
	logger *slog.Logger
}

// cronManager 负责引擎内持久化定时调度的后台协程与内置 cron__* 工具集。
//
// 定时协程只负责在到点时把条目原子写入统一待办队列并通知唤醒通道，不替模型自动延后或退避。
type cronManager struct {
	// store 是定时唤醒持久化端口。
	store storecontract.CronStore
	// cancelTimeout 是撤回推迟定时时的兜底超时时长。
	cancelTimeout time.Duration
	// retryBackoff 是到点扫描失败后的重试等待时长。
	retryBackoff time.Duration
	// wakeCh 在到点写入新待办后非阻塞通知上层主循环。
	wakeCh chan<- struct{}
	// events 是可选的后台事件接收槽。
	events llmcontract.EventSink
	// logger 是结构化日志器。
	logger *slog.Logger
	// notifyCh 是容量为 1 的调度变更通知通道，用于打断长睡眠并按最新 NextFireAt 重新等待。
	notifyCh chan struct{}
}

// newCronManager 构造 [cronManager]。
func newCronManager(store storecontract.CronStore, opts cronOptions) *cronManager {
	if opts.cancelTimeout <= 0 {
		opts.cancelTimeout = defaultCronCancelTimeout
	}
	if opts.retryBackoff <= 0 {
		opts.retryBackoff = defaultCronRetryBackoff
	}
	if opts.logger == nil {
		opts.logger = slog.Default()
	}
	return &cronManager{
		store:         store,
		cancelTimeout: opts.cancelTimeout,
		retryBackoff:  opts.retryBackoff,
		wakeCh:        opts.wakeCh,
		events:        opts.events,
		logger:        opts.logger,
		notifyCh:      make(chan struct{}, 1),
	}
}

// signalWake 非阻塞向外部唤醒通道发送信号。
func (m *cronManager) signalWake() {
	if m.wakeCh == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// emitFired 通过事件槽记录一条已触发的定时条目。
func (m *cronManager) emitFired(entry storecontract.CronEntry) {
	if m.events == nil {
		return
	}
	m.events.Emit("cron_fire",
		slog.String("cron_id", entry.ID),
		slog.String("todo_id", entry.TodoID),
		slog.String("status", string(entry.Status)),
		slog.String("fire_at", entry.FireAt.UTC().Format(time.RFC3339Nano)),
		slog.String("content", entry.Reason),
	)
}

// signalSchedule 非阻塞通知定时后台协程重新计算最近触发时刻。
func (m *cronManager) signalSchedule() {
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
}

// drainNotify 排空已有的调度变更信号，避免扫描前遗留多余唤醒。
func (m *cronManager) drainNotify() {
	select {
	case <-m.notifyCh:
	default:
	}
}

// run 驱动零忙轮询的后台定时协程：无待触发条目时阻塞等待变更通知，有条目时精确等待最早触发时刻。
func (m *cronManager) run(ctx context.Context) {
	for ctx.Err() == nil {
		m.drainNotify()
		res, err := m.store.FireDueCrons(ctx, time.Now().UTC())
		// 同批中已成功写入待办的条目仍要唤醒主循环；todo_in 由主循环读取待办时补记。
		for _, entry := range res.Fired {
			m.emitFired(entry)
		}
		if res.NewlyNotified > 0 {
			m.signalWake()
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.logger.Error("engine: fire due crons failed", "err", err)
			m.waitRetry(ctx)
			continue
		}
		m.waitNext(ctx, res.NextFireAt)
	}
}

// waitRetry 在扫描失败后短暂等待重试，同时响应 ctx 取消或新的调度变更。
func (m *cronManager) waitRetry(ctx context.Context) {
	timer := time.NewTimer(m.retryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-m.notifyCh:
	case <-timer.C:
	}
}

// waitNext 阻塞等待最早触发时刻、调度变更通知或 ctx 取消。
func (m *cronManager) waitNext(ctx context.Context, nextAt time.Time) {
	if nextAt.IsZero() {
		select {
		case <-ctx.Done():
		case <-m.notifyCh:
		}
		return
	}
	delay := time.Until(nextAt)
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-m.notifyCh:
	case <-timer.C:
	}
}

// schedule 持久化一条定时唤醒并通知后台协程刷新等待定时器。
func (m *cronManager) schedule(ctx context.Context, in storecontract.CronScheduleInput) (storecontract.CronEntry, error) {
	entry, err := m.store.ScheduleCron(ctx, in)
	if err != nil {
		return storecontract.CronEntry{}, err
	}
	m.signalSchedule()
	return entry, nil
}

// cancel 取消一条仍处于 pending 状态的定时唤醒。
func (m *cronManager) cancel(ctx context.Context, id string) (bool, error) {
	cancelled, err := m.store.CancelCron(ctx, id)
	if err != nil {
		return false, err
	}
	if cancelled {
		m.signalSchedule()
	}
	return cancelled, nil
}

// cancelByTodo 取消绑定到 todoID 的全部 pending 定时唤醒。
func (m *cronManager) cancelByTodo(ctx context.Context, todoID string) (int, error) {
	cancelled, err := m.store.CancelCronsByTodo(ctx, todoID)
	if err != nil {
		return 0, err
	}
	if cancelled > 0 {
		m.signalSchedule()
	}
	return cancelled, nil
}

// deferTodo 为待办安排确定性 ID 的未来唤醒，并绑定 todoID 以便办完或放弃时自动清理。
func (m *cronManager) deferTodo(ctx context.Context, in deferTodoInput) (storecontract.CronEntry, error) {
	fireAt, err := parseCronFireAt(in.After, in.At, time.Now().UTC())
	if err != nil {
		return storecontract.CronEntry{}, err
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = in.Todo.Title
	}
	payloadRaw, err := json.Marshal(map[string]string{
		"deferred_todo_id": in.Todo.ID,
		"title":            in.Todo.Title,
		"detail":           in.Todo.Detail,
		"source":           in.Todo.Source,
		"reason":           reason,
	})
	if err != nil {
		return storecontract.CronEntry{}, err
	}
	return m.schedule(ctx, storecontract.CronScheduleInput{
		ID:      deferCronID(in.Todo.ID),
		FireAt:  fireAt,
		Reason:  reason,
		Payload: payloadRaw,
		TodoID:  in.Todo.ID,
	})
}

// cancelDeferredTodo 在推迟标记失败时尽力撤回刚刚安排的定时唤醒；仅确认撤回成功时返回 true。
func (m *cronManager) cancelDeferredTodo(ctx context.Context, todoID string) bool {
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cancelTimeout)
	defer cancel()
	cancelled, err := m.cancel(callCtx, deferCronID(todoID))
	if err != nil {
		m.logger.Warn("engine: cancel deferred cron failed", "todo_id", todoID, "err", err)
		return false
	}
	if !cancelled {
		m.logger.Warn("engine: deferred cron not pending when cancelling", "todo_id", todoID)
		return false
	}
	return true
}

// ListTools 返回内置 cron__* 工具集说明；超时策略由上层统一补齐为仅允许前台执行。
func (m *cronManager) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolCronNow,
			Description: "Return the current local timestamp and weekday.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        ToolCronSchedule,
			Description: "Schedule a persisted future wakeup event (provide exactly one of after duration or at RFC3339). Use this to defer future work or set follow-up reminders.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Optional cron ID (overwrites existing pending entry with same ID)"},"after":{"type":"string","description":"Relative Go duration (e.g. 30m, 2h, 5s)"},"at":{"type":"string","description":"Absolute RFC3339 timestamp"},"reason":{"type":"string","description":"Reminder reason surfaced on wakeup"},"payload":{"type":"string","description":"Optional JSON string or text payload"},"todo_id":{"type":"string","description":"Optional todo ID to bind; pending entry is cancelled when that todo is completed or abandoned"}}}`),
		},
		{
			Name:        ToolCronCancel,
			Description: "Cancel a pending scheduled cron wakeup by ID.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Cron ID to cancel"}},"required":["id"]}`),
		},
		{
			Name:        ToolCronList,
			Description: "List scheduled cron wakeup entries (default status: pending).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"Filter: pending (default), fired, cancelled, or all"}}}`),
		},
	}
}

// Call 执行内置 cron__* 工具调用。
func (m *cronManager) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolCronNow:
		return m.callNow(call), nil
	case ToolCronSchedule:
		return m.callSchedule(ctx, call), nil
	case ToolCronCancel:
		return m.callCancel(ctx, call), nil
	case ToolCronList:
		return m.callList(ctx, call), nil
	default:
		return cronToolErrResult(call, "unknown cron tool "+call.Name), nil
	}
}

// callNow 处理 cron__now 调用。
func (m *cronManager) callNow(call llmcontract.ToolCall) llmcontract.ToolResult {
	now := time.Now()
	return llmcontract.ToolResult{
		ToolCallID: call.ID,
		Name:       call.Name,
		Content:    fmt.Sprintf("%s (%s)", now.Format(time.RFC3339), now.Weekday().String()),
	}
}

// callSchedule 处理 cron__schedule 调用。
func (m *cronManager) callSchedule(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID      string `json:"id"`
		After   string `json:"after"`
		At      string `json:"at"`
		Reason  string `json:"reason"`
		Payload string `json:"payload"`
		TodoID  string `json:"todo_id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return cronToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	fireAt, err := parseCronFireAt(args.After, args.At, time.Now().UTC())
	if err != nil {
		return cronToolErrResult(call, err.Error())
	}
	entry, err := m.schedule(ctx, storecontract.CronScheduleInput{
		ID:      strings.TrimSpace(args.ID),
		FireAt:  fireAt,
		Reason:  strings.TrimSpace(args.Reason),
		Payload: normalizeCronPayload(args.Payload),
		TodoID:  strings.TrimSpace(args.TodoID),
	})
	if err != nil {
		return cronToolErrResult(call, err.Error())
	}
	return cronToolJSONResult(call, entry)
}

// callCancel 处理 cron__cancel 调用。
func (m *cronManager) callCancel(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return cronToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return cronToolErrResult(call, "id is required")
	}
	cancelled, err := m.cancel(ctx, id)
	if err != nil {
		return cronToolErrResult(call, err.Error())
	}
	if !cancelled {
		return cronToolErrResult(call, fmt.Sprintf("cron %q not found or not pending", id))
	}
	return cronToolJSONResult(call, map[string]any{"id": id, "status": storecontract.CronCancelled})
}

// callList 处理 cron__list 调用；传入 all 或空值按规则过滤。
func (m *cronManager) callList(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return cronToolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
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
		return cronToolErrResult(call, err.Error())
	}
	if len(items) == 0 {
		return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
	}
	return cronToolJSONResult(call, items)
}
