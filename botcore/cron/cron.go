package cron

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// defaultCancelTimeout 是撤回推迟定时的默认兜底超时时长。
	defaultCancelTimeout = 2 * time.Minute
	// defaultRetryBackoff 是到点扫描失败后的默认重试等待时长。
	defaultRetryBackoff = time.Second
)

// Options 配置 [Manager] 的超时、退避与外部通知通道。
type Options struct {
	// CancelTimeout 是撤回推迟定时时的兜底超时时长；<=0 时默认 2 分钟。
	CancelTimeout time.Duration
	// RetryBackoff 是到点扫描失败后的重试等待时长；<=0 时默认 1 秒。
	RetryBackoff time.Duration
	// WakeCh 可选；到点写入新待办后非阻塞投递唤醒信号。
	WakeCh chan<- struct{}
	// Events 可选；记录后台到点触发的 cron_fire 事件。
	Events llmcontract.EventSink
	// Logger 是结构化日志器；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Manager 负责持久化定时调度的后台协程与内置 cron__* 工具集。
//
// 定时协程只负责在到点时把条目原子写入统一待办队列并通知唤醒通道，不替模型自动延后或退避。
type Manager struct {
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

// New 构造 [Manager]。
func New(store storecontract.CronStore, opts Options) *Manager {
	if opts.CancelTimeout <= 0 {
		opts.CancelTimeout = defaultCancelTimeout
	}
	if opts.RetryBackoff <= 0 {
		opts.RetryBackoff = defaultRetryBackoff
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Manager{
		store:         store,
		cancelTimeout: opts.CancelTimeout,
		retryBackoff:  opts.RetryBackoff,
		wakeCh:        opts.WakeCh,
		events:        opts.Events,
		logger:        opts.Logger,
		notifyCh:      make(chan struct{}, 1),
	}
}

// signalWake 非阻塞向外部唤醒通道发送信号。
func (m *Manager) signalWake() {
	if m.wakeCh == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// emitFired 通过事件槽记录一条已触发的定时条目。
func (m *Manager) emitFired(entry storecontract.CronEntry) {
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
func (m *Manager) signalSchedule() {
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
}

// drainNotify 排空已有的调度变更信号，避免扫描前遗留多余唤醒。
func (m *Manager) drainNotify() {
	select {
	case <-m.notifyCh:
	default:
	}
}

// Run 驱动零忙轮询的后台定时协程：无待触发条目时阻塞等待变更通知，有条目时精确等待最早触发时刻。
func (m *Manager) Run(ctx context.Context) {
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
			m.logger.Error("cron: fire due crons failed", "err", err)
			m.waitRetry(ctx)
			continue
		}
		m.waitNext(ctx, res.NextFireAt)
	}
}

// waitRetry 在扫描失败后短暂等待重试，同时响应 ctx 取消或新的调度变更。
func (m *Manager) waitRetry(ctx context.Context) {
	timer := time.NewTimer(m.retryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-m.notifyCh:
	case <-timer.C:
	}
}

// waitNext 阻塞等待最早触发时刻、调度变更通知或 ctx 取消。
func (m *Manager) waitNext(ctx context.Context, nextAt time.Time) {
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

// Schedule 持久化一条定时唤醒并通知后台协程刷新等待定时器。
func (m *Manager) Schedule(ctx context.Context, in storecontract.CronScheduleInput) (storecontract.CronEntry, error) {
	entry, err := m.store.ScheduleCron(ctx, in)
	if err != nil {
		return storecontract.CronEntry{}, err
	}
	m.signalSchedule()
	return entry, nil
}

// Cancel 取消一条仍处于 pending 状态的定时唤醒。
func (m *Manager) Cancel(ctx context.Context, id string) (bool, error) {
	cancelled, err := m.store.CancelCron(ctx, id)
	if err != nil {
		return false, err
	}
	if cancelled {
		m.signalSchedule()
	}
	return cancelled, nil
}

// CancelByTodo 取消绑定到 todoID 的全部 pending 定时唤醒。
func (m *Manager) CancelByTodo(ctx context.Context, todoID string) (int, error) {
	cancelled, err := m.store.CancelCronsByTodo(ctx, todoID)
	if err != nil {
		return 0, err
	}
	if cancelled > 0 {
		m.signalSchedule()
	}
	return cancelled, nil
}

// DeferTodo 为待办安排确定性 ID 的未来唤醒，并绑定 todoID 以便办完或放弃时自动清理。
func (m *Manager) DeferTodo(ctx context.Context, in DeferInput) (storecontract.CronEntry, error) {
	fireAt, err := parseFireAt(in.After, in.At, time.Now().UTC())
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
	return m.Schedule(ctx, storecontract.CronScheduleInput{
		ID:      DeferCronID(in.Todo.ID),
		FireAt:  fireAt,
		Reason:  reason,
		Payload: payloadRaw,
		TodoID:  in.Todo.ID,
	})
}

// CancelDeferredTodo 在推迟标记失败时尽力撤回刚刚安排的定时唤醒；仅确认撤回成功时返回 true。
func (m *Manager) CancelDeferredTodo(ctx context.Context, todoID string) bool {
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cancelTimeout)
	defer cancel()
	cancelled, err := m.Cancel(callCtx, DeferCronID(todoID))
	if err != nil {
		m.logger.Warn("cron: cancel deferred cron failed", "todo_id", todoID, "err", err)
		return false
	}
	if !cancelled {
		m.logger.Warn("cron: deferred cron not pending when cancelling", "todo_id", todoID)
		return false
	}
	return true
}
