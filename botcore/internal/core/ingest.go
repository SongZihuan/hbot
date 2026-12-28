package core

import (
	"context"
	"time"
)

// IngestEvent 对 ev 做分流并持久化写入 Inbox，同时原子推进 cursor。
//
// 可与 [Engine.Run] 或 [Engine.HandleEvent] 并发调用。
// 分流结果决定后续调度：
//   - [TriageDrop]：丢弃事件，但仍推进上游 cursor。
//   - [TriageInterrupt]：忙碌时打断当前步骤，并唤醒主循环。
//   - [TriageInject]：忙碌时折叠进当前轮次。
//   - [TriagePassive]：先积压，达到 [EngineConfig.PassiveMaxBatch] 再唤醒。
//   - 其他：按下一轮唤醒处理。
func (e *Engine) IngestEvent(ctx context.Context, ev IncomingEvent) error {
	e.mu.Lock()
	busy := e.busy
	activity := e.currentActivity
	e.mu.Unlock()

	triageCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	action, err := e.triage.Triage(triageCtx, TriageInput{
		Event:           ev,
		EngineBusy:      busy,
		CurrentActivity: activity,
	})
	cancel()
	if err != nil || !action.Valid() {
		if busy {
			action = TriageInject
		} else {
			action = TriageNextTurn
		}
	}

	if action == TriageDrop {
		if ev.Cursor != "" && ev.EventName != "" {
			_ = e.state.SaveEventCursor(ctx, EventCursor{
				EndpointID: ev.EndpointID,
				EventName:  ev.EventName,
				Cursor:     ev.Cursor,
				UpdatedAt:  time.Now().UTC(),
			})
		}
		e.logger.Debug("core: dropped event by triage", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	inEv := InboxEvent{
		EndpointID: ev.EndpointID,
		EventID:    ev.EventID,
		EventName:  ev.EventName,
		Cursor:     ev.Cursor,
		Text:       ev.Text,
		RawData:    ev.RawData,
		Status:     InboxUnread,
		Policy:     string(action),
		Timestamp:  ts,
		ReceivedAt: time.Now().UTC(),
	}

	id, newly, err := e.enqueueInbox(ctx, inEv)
	if err != nil {
		return err
	}
	if !newly {
		e.logger.Debug("core: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}
	inEv.ID = id

	e.mu.Lock()
	switch action {
	case TriageInterrupt:
		if e.busy {
			e.queuedMidTurn = append(e.queuedMidTurn, inEv)
			e.triggerInterruptLocked()
		}
		e.mu.Unlock()
		e.signalWake()
	case TriageInject:
		if e.busy {
			e.queuedMidTurn = append(e.queuedMidTurn, inEv)
		}
		e.mu.Unlock()
		e.signalWake()
	case TriagePassive:
		e.passiveUnread++
		if e.passiveSince.IsZero() {
			e.passiveSince = time.Now()
		}
		shouldWake := e.passiveUnread >= e.cfg.PassiveMaxBatch
		e.mu.Unlock()
		if shouldWake {
			e.signalWake()
		}
	default: // 默认按下一轮唤醒处理
		e.mu.Unlock()
		e.signalWake()
	}
	return nil
}

// HandleEvent 写入 ev；若为新事件则执行一次同步唤醒周期。
//
// 重复 event_id 会被忽略，不会再次唤醒。
func (e *Engine) HandleEvent(ctx context.Context, ev IncomingEvent) error {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	inEv := InboxEvent{
		EndpointID: ev.EndpointID,
		EventID:    ev.EventID,
		EventName:  ev.EventName,
		Cursor:     ev.Cursor,
		Text:       ev.Text,
		RawData:    ev.RawData,
		Status:     InboxUnread,
		Policy:     string(TriageNextTurn),
		Timestamp:  ts,
		ReceivedAt: time.Now().UTC(),
	}
	id, newly, err := e.enqueueInbox(ctx, inEv)
	if err != nil {
		return err
	}
	if !newly {
		e.logger.Debug("core: skipping duplicate event", "endpoint", ev.EndpointID, "event_id", ev.EventID)
		return nil
	}
	inEv.ID = id
	return e.runWakeCycle(ctx, []InboxEvent{inEv})
}

// signalWake 非阻塞地通知主循环有新事件可消费。
func (e *Engine) signalWake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

// currentInterruptChan 返回当前唤醒周期的打断通道；若尚未创建则补建。
func (e *Engine) currentInterruptChan() chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.interruptCh == nil {
		e.interruptCh = make(chan struct{})
	}
	return e.interruptCh
}

// triggerInterruptLocked 关闭打断通道，通知正在进行的模型或工具调用尽快停下。
func (e *Engine) triggerInterruptLocked() {
	if e.interruptCh == nil {
		return
	}
	select {
	case <-e.interruptCh:
		// 通道已经关闭。
	default:
		close(e.interruptCh)
	}
}

// resetInterruptChan 在仍处于忙碌时重建打断通道，便于后续步骤继续监听。
func (e *Engine) resetInterruptChan() {
	e.mu.Lock()
	if e.busy {
		e.interruptCh = make(chan struct{})
	}
	e.mu.Unlock()
}

// popMidTurnEvents 取出并清空本轮中途到达的事件，供步间折叠。
func (e *Engine) popMidTurnEvents() []InboxEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.queuedMidTurn) == 0 {
		return nil
	}
	out := e.queuedMidTurn
	e.queuedMidTurn = nil
	return out
}

// peekMidTurnEvents 查看是否还有未折叠的中途事件，但不取出。
func (e *Engine) peekMidTurnEvents() []InboxEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.queuedMidTurn
}

// drainWakeBatch 按 [wakeMode] 决定是否取出未读批次。
//
// 返回值：
//   - 非空切片：本轮应消费的未读事件。
//   - 空切片：Inbox 为空，或纯被动事件尚未达到唤醒条件。
func (e *Engine) drainWakeBatch(ctx context.Context, mode wakeMode) ([]InboxEvent, error) {
	unread, err := e.listInbox(ctx, InboxUnread, 50)
	if err != nil {
		return nil, err
	}
	if len(unread) == 0 {
		e.mu.Lock()
		e.passiveUnread = 0
		e.passiveSince = time.Time{}
		e.mu.Unlock()
		return nil, nil
	}

	hasActive := false
	passiveCount := 0
	for _, ev := range unread {
		if TriageAction(ev.Policy) == TriagePassive {
			passiveCount++
		} else {
			hasActive = true
		}
	}
	if !hasActive && mode != wakePassiveTimeout && passiveCount < e.cfg.PassiveMaxBatch {
		e.mu.Lock()
		e.passiveUnread = passiveCount
		if e.passiveSince.IsZero() {
			e.passiveSince = time.Now()
		}
		e.mu.Unlock()
		return nil, nil
	}

	// 全部未读事件（主动事件捎带被动事件）按顺序一起唤醒。
	e.mu.Lock()
	e.passiveUnread = 0
	e.passiveSince = time.Time{}
	e.queuedMidTurn = nil
	e.mu.Unlock()
	return unread, nil
}

// enqueueInbox 把事件写入 [StateStore]。
//
// 返回值：
//   - id：落盘后的 Inbox 主键。
//   - inserted == true：这是新事件。
//   - inserted == false：重复 event_id 被忽略。
func (e *Engine) enqueueInbox(ctx context.Context, ev InboxEvent) (id int64, inserted bool, err error) {
	return e.state.EnqueueInbox(ctx, ev)
}

// listInbox 按状态列出 Inbox 事件，供唤醒批次与元工具查询。
func (e *Engine) listInbox(ctx context.Context, status InboxStatus, limit int) ([]InboxEvent, error) {
	return e.state.ListInbox(ctx, status, limit)
}

// markInboxRead 把指定 Inbox 事件标为已读，满足休眠门禁。
func (e *Engine) markInboxRead(ctx context.Context, ids []int64) error {
	return e.state.MarkInboxRead(ctx, ids)
}

// recordInboxFailure 记录本轮失败次数，达到上限后把事件转为 dead。
func (e *Engine) recordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error {
	return e.state.RecordInboxFailure(ctx, ids, errMsg, maxAttempts)
}
