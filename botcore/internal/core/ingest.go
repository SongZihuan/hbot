package core

import (
	"context"
	"time"
)

// IngestEvent 对 ev 做分流并持久化写入 Inbox（同时原子推进 cursor）。
// 可与 Run 或 HandleEvent 并发调用。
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
		if e.memory != nil && ev.Cursor != "" && ev.EventName != "" {
			_ = e.memory.SaveEventCursor(ctx, EventCursor{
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
	default: // TriageNextTurn
		e.mu.Unlock()
		e.signalWake()
	}
	return nil
}

// HandleEvent 写入 ev；若为新事件则执行一次同步唤醒周期。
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

func (e *Engine) signalWake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) currentInterruptChan() chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.interruptCh == nil {
		e.interruptCh = make(chan struct{})
	}
	return e.interruptCh
}

func (e *Engine) triggerInterruptLocked() {
	if e.interruptCh == nil {
		return
	}
	select {
	case <-e.interruptCh:
		// Already closed.
	default:
		close(e.interruptCh)
	}
}

func (e *Engine) resetInterruptChan() {
	e.mu.Lock()
	if e.busy {
		e.interruptCh = make(chan struct{})
	}
	e.mu.Unlock()
}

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

func (e *Engine) peekMidTurnEvents() []InboxEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.queuedMidTurn
}

func (e *Engine) drainWakeBatch(ctx context.Context, includePassiveOnly bool) ([]InboxEvent, error) {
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
	if !hasActive && !includePassiveOnly && passiveCount < e.cfg.PassiveMaxBatch {
		e.mu.Lock()
		e.passiveUnread = passiveCount
		if e.passiveSince.IsZero() {
			e.passiveSince = time.Now()
		}
		e.mu.Unlock()
		return nil, nil
	}

	// All unread events (active + passive piggybacking) wake together in order.
	e.mu.Lock()
	e.passiveUnread = 0
	e.passiveSince = time.Time{}
	e.queuedMidTurn = nil
	e.mu.Unlock()
	return unread, nil
}

// --- Storage helpers supporting both MemoryStore and in-memory fallback ---

func (e *Engine) enqueueInbox(ctx context.Context, ev InboxEvent) (int64, bool, error) {
	if e.memory != nil {
		return e.memory.EnqueueInbox(ctx, ev)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if ev.EventID != "" {
		key := ev.EndpointID + "\x00" + ev.EventID
		if e.memSeen[key] {
			return 0, false, nil
		}
		e.memSeen[key] = true
	}
	e.memNextID++
	ev.ID = e.memNextID
	ev.Status = InboxUnread
	e.memInbox = append(e.memInbox, ev)
	return ev.ID, true, nil
}

func (e *Engine) listInbox(ctx context.Context, status InboxStatus, limit int) ([]InboxEvent, error) {
	if e.memory != nil {
		return e.memory.ListInbox(ctx, status, limit)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []InboxEvent
	for _, ev := range e.memInbox {
		if status == "" || ev.Status == status {
			out = append(out, ev)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (e *Engine) markInboxRead(ctx context.Context, ids []int64) error {
	if e.memory != nil {
		return e.memory.MarkInboxRead(ctx, ids)
	}
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	e.mu.Lock()
	for i := range e.memInbox {
		if _, ok := set[e.memInbox[i].ID]; ok {
			e.memInbox[i].Status = InboxRead
		}
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) recordInboxFailure(ctx context.Context, ids []int64, errMsg string, maxAttempts int) error {
	if e.memory != nil {
		return e.memory.RecordInboxFailure(ctx, ids, errMsg, maxAttempts)
	}
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	e.mu.Lock()
	for i := range e.memInbox {
		if _, ok := set[e.memInbox[i].ID]; !ok {
			continue
		}
		if e.memInbox[i].Status == InboxRead {
			continue
		}
		e.memInbox[i].Attempts++
		e.memInbox[i].LastError = errMsg
		if maxAttempts > 0 && e.memInbox[i].Attempts >= maxAttempts {
			e.memInbox[i].Status = InboxDead
		}
	}
	e.mu.Unlock()
	return nil
}
