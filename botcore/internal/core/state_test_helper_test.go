package core

import (
	"context"
	"sort"
	"sync"
)

// memStateStore 是单测用的内存 StateStore 替身。
type memStateStore struct {
	mu       sync.Mutex
	nextID   int64
	timeline []Message
	summary  *TimelineSummary
	inbox    []InboxEvent
	seen     map[string]bool
	cursors  map[string]string
	hooks    map[string]HookSpec
	routines map[string]RoutineSpec
}

func newMemStateStore() *memStateStore {
	return &memStateStore{
		seen:     make(map[string]bool),
		cursors:  make(map[string]string),
		hooks:    make(map[string]HookSpec),
		routines: make(map[string]RoutineSpec),
	}
}

func (s *memStateStore) AppendTimeline(_ context.Context, msg Message) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	msg.ID = s.nextID
	s.timeline = append(s.timeline, msg)
	return msg.ID, nil
}

func (s *memStateStore) ListActiveTimeline(_ context.Context, limit int) ([]Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := s.timeline
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]Message, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (s *memStateStore) CompactTimeline(_ context.Context, upToID int64, summary TimelineSummary) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]Message, 0, len(s.timeline))
	for _, m := range s.timeline {
		if m.ID > upToID {
			kept = append(kept, m)
		}
	}
	s.timeline = kept
	cp := summary
	s.summary = &cp
	return nil
}

func (s *memStateStore) LoadSummary(_ context.Context) (*TimelineSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary == nil {
		return nil, nil
	}
	cp := *s.summary
	return &cp, nil
}

func (s *memStateStore) EnqueueInbox(_ context.Context, ev InboxEvent) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev.Cursor != "" && ev.EventName != "" {
		s.cursors[ev.EndpointID+"\x00"+ev.EventName] = ev.Cursor
	}
	if ev.EventID != "" {
		k := ev.EndpointID + "\x00" + ev.EventID
		if s.seen[k] {
			return 0, false, nil
		}
		s.seen[k] = true
	}
	s.nextID++
	ev.ID = s.nextID
	ev.Status = InboxUnread
	s.inbox = append(s.inbox, ev)
	return ev.ID, true, nil
}

func (s *memStateStore) ListInbox(_ context.Context, status InboxStatus, limit int) ([]InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []InboxEvent
	for _, ev := range s.inbox {
		if status == "" || ev.Status == status {
			out = append(out, ev)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *memStateStore) MarkInboxRead(_ context.Context, ids []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	for i := range s.inbox {
		if set[s.inbox[i].ID] {
			s.inbox[i].Status = InboxRead
		}
	}
	return nil
}

func (s *memStateStore) RecordInboxFailure(_ context.Context, ids []int64, errMsg string, maxAttempts int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	for i := range s.inbox {
		if !set[s.inbox[i].ID] || s.inbox[i].Status == InboxRead {
			continue
		}
		s.inbox[i].Attempts++
		s.inbox[i].LastError = errMsg
		if maxAttempts > 0 && s.inbox[i].Attempts >= maxAttempts {
			s.inbox[i].Status = InboxDead
		}
	}
	return nil
}

func (s *memStateStore) GetEventCursor(_ context.Context, endpointID, eventName string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursors[endpointID+"\x00"+eventName], nil
}

func (s *memStateStore) SaveEventCursor(_ context.Context, cursor EventCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[cursor.EndpointID+"\x00"+cursor.EventName] = cursor.Cursor
	return nil
}

func (s *memStateStore) PutHook(_ context.Context, h HookSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks[h.ID] = h
	return nil
}

func (s *memStateStore) DeleteHook(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hooks, id)
	return nil
}

func (s *memStateStore) ListHooks(_ context.Context, slot HookSlot) ([]HookSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []HookSpec
	for _, h := range s.hooks {
		if slot == "" || h.Slot == slot {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Slot != out[j].Slot {
			return out[i].Slot < out[j].Slot
		}
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *memStateStore) PutRoutine(_ context.Context, r RoutineSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routines[r.Name] = r
	return nil
}

func (s *memStateStore) DeleteRoutine(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.routines, name)
	return nil
}

func (s *memStateStore) ListRoutines(_ context.Context) ([]RoutineSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []RoutineSpec
	for _, r := range s.routines {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *memStateStore) Close() error { return nil }
