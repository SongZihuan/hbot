package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memStore struct {
	mu          sync.Mutex
	nextMsgID   int64
	msgs        []Message
	sum         *TimelineSummary
	nextInboxID int64
	rows        map[int64]InboxRecord
	dedup       map[string]struct{}
}

func newMemStore() *memStore {
	return &memStore{
		rows:  make(map[int64]InboxRecord),
		dedup: make(map[string]struct{}),
	}
}

func (m *memStore) AppendTimeline(_ context.Context, msg Message) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextMsgID++
	msg.ID = m.nextMsgID
	m.msgs = append(m.msgs, msg)
	return msg.ID, nil
}

func (m *memStore) ListActiveTimeline(_ context.Context, limit int) ([]Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit > 0 && len(m.msgs) > limit {
		return append([]Message(nil), m.msgs[len(m.msgs)-limit:]...), nil
	}
	return append([]Message(nil), m.msgs...), nil
}

func (m *memStore) CompactTimeline(_ context.Context, upToID int64, sum TimelineSummary) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := sum
	m.sum = &cp
	var kept []Message
	for _, msg := range m.msgs {
		if msg.ID > upToID {
			kept = append(kept, msg)
		}
	}
	m.msgs = kept
	return nil
}

func (m *memStore) LoadSummary(_ context.Context) (*TimelineSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sum, nil
}

func (m *memStore) EnqueueInbox(_ context.Context, ev InboxRecord) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ev.EventID != "" {
		k := ev.EndpointID + ":" + ev.EventID
		if _, ok := m.dedup[k]; ok {
			return 0, false, nil
		}
		m.dedup[k] = struct{}{}
	}
	m.nextInboxID++
	ev.ID = m.nextInboxID
	m.rows[ev.ID] = ev
	return ev.ID, true, nil
}

func (m *memStore) ListInbox(_ context.Context, status InboxStatus, _ int) ([]InboxRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []InboxRecord
	for _, r := range m.rows {
		if status == "" || r.Status == status {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) MarkInboxRead(_ context.Context, ids []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if r, ok := m.rows[id]; ok {
			r.Status = InboxRead
			m.rows[id] = r
		}
	}
	return nil
}

func (m *memStore) RecordInboxFailure(_ context.Context, ids []int64, errMsg string, maxAttempts int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if r, ok := m.rows[id]; ok && r.Status != InboxRead {
			r.Attempts++
			r.LastError = errMsg
			if r.Attempts >= maxAttempts {
				r.Status = InboxDead
			}
			m.rows[id] = r
		}
	}
	return nil
}

type funcProgram struct {
	fn func(StateView, Event) ([]Directive, error)
}

func (p funcProgram) Decide(s StateView, ev Event) ([]Directive, error) { return p.fn(s, ev) }

type funcModel struct {
	fn func(context.Context, ThinkRequest) (*ThinkResponse, error)
}

func (m funcModel) Generate(ctx context.Context, req ThinkRequest) (*ThinkResponse, error) {
	return m.fn(ctx, req)
}

type funcToolset struct {
	specs []ToolSpec
	fn    func(context.Context, ToolCall) (ToolResult, error)
}

func (t funcToolset) ListTools() []ToolSpec { return t.specs }
func (t funcToolset) Call(ctx context.Context, call ToolCall) (ToolResult, error) {
	return t.fn(ctx, call)
}

func TestEngineMultipleModelsToolsetsAndTargetedCancel(t *testing.T) {
	var fastCancelled, deepFinished, sawIM, sawLocal atomic.Bool
	fastStarted := make(chan struct{})
	deepGate := make(chan struct{})

	prog := funcProgram{fn: func(s StateView, ev Event) ([]Directive, error) {
		switch ev.Kind {
		case EventExternal:
			if ev.Obs.Text == "start" {
				return []Directive{{Kind: DirectiveThink, Model: "fast"}, {Kind: DirectiveThink, Model: "deep"}}, nil
			}
			if ev.Obs.Text == "kill-fast" {
				for _, th := range s.ActiveThinks {
					if th.Model == "fast" {
						return []Directive{{Kind: DirectiveCancelThink, ThinkID: th.ID}}, nil
					}
				}
			}
		case EventThinkDone:
			out := make([]Directive, 0, len(ev.ToolCalls))
			for _, tc := range ev.ToolCalls {
				out = append(out, Directive{Kind: DirectiveAct, CallID: tc.ID, Tool: tc.Name, Args: tc.Arguments})
			}
			return out, nil
		}
		return nil, nil
	}}

	fastModel := funcModel{fn: func(ctx context.Context, _ ThinkRequest) (*ThinkResponse, error) {
		close(fastStarted)
		<-ctx.Done()
		fastCancelled.Store(true)
		return nil, ctx.Err()
	}}
	deepModel := funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) {
		<-deepGate
		deepFinished.Store(true)
		return &ThinkResponse{ToolCalls: []ToolCall{
			{ID: "t1", Name: "im__reply", Arguments: json.RawMessage(`{}`)},
			{ID: "t2", Name: "local__ping", Arguments: json.RawMessage(`{}`)},
		}}, nil
	}}
	imTS := funcToolset{specs: []ToolSpec{{Name: "im__reply"}}, fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
		sawIM.Store(true)
		return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "ok"}, nil
	}}
	localTS := funcToolset{specs: []ToolSpec{{Name: "local__ping"}}, fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
		sawLocal.Store(true)
		return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "ok"}, nil
	}}

	obsCh := make(chan Observation, 4)
	src := EventSourceFunc(func(ctx context.Context, emit EventSink) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case obs := <-obsCh:
				if !emit(ctx, Event{Kind: EventExternal, Obs: obs}) {
					return nil
				}
			}
		}
	})

	eng, err := New(Deps{
		Config:   Config{BotID: "b1"},
		Store:    newMemStore(),
		Sources:  map[string]EventSource{"test": src},
		Models:   map[string]Model{"fast": fastModel, "deep": deepModel},
		Toolsets: map[string]Toolset{"im": imTS, "local": localTS},
		Program:  prog,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()
	obsCh <- Observation{EndpointID: "u", EventID: "e1", Text: "start"}
	<-fastStarted
	obsCh <- Observation{EndpointID: "u", EventID: "e2", Text: "kill-fast"}
	time.Sleep(20 * time.Millisecond)
	close(deepGate)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (!sawIM.Load() || !sawLocal.Load() || !fastCancelled.Load()) {
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !fastCancelled.Load() || !deepFinished.Load() || !sawIM.Load() || !sawLocal.Load() {
		t.Fatalf("unexpected result: fastCancelled=%v deepFinished=%v sawIM=%v sawLocal=%v",
			fastCancelled.Load(), deepFinished.Load(), sawIM.Load(), sawLocal.Load())
	}
}

func TestEngineActionTimeoutAndStaleResult(t *testing.T) {
	var step atomic.Int32
	var sawTimeout atomic.Bool

	prog := funcProgram{fn: func(s StateView, ev Event) ([]Directive, error) {
		switch ev.Kind {
		case EventExternal:
			if !s.Thinking && s.ActiveActions == 0 {
				return []Directive{{Kind: DirectiveThink}}, nil
			}
		case EventThinkDone:
			if len(ev.ToolCalls) > 0 {
				return []Directive{{Kind: DirectiveAct, CallID: ev.ToolCalls[0].ID, Tool: ev.ToolCalls[0].Name}}, nil
			}
		case EventActionDone, EventActionFailed:
			if s.ActiveActions == 0 && !s.Thinking {
				return []Directive{{Kind: DirectiveThink}}, nil
			}
		case EventInternal:
			if ev.Name == EventNameActionTimeout {
				return []Directive{{Kind: DirectiveCancelAction, CallID: ev.CallID}}, nil
			}
		}
		return nil, nil
	}}
	doneThink := make(chan struct{}, 1)
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		if step.Add(1) == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "h1", Name: "hang"}}}, nil
		}
		for _, m := range req.Messages {
			if m.ToolResult != nil && strings.Contains(m.ToolResult.Content, "timed out") {
				sawTimeout.Store(true)
			}
		}
		select {
		case doneThink <- struct{}{}:
		default:
		}
		return &ThinkResponse{Content: "done"}, nil
	}}
	ts := funcToolset{specs: []ToolSpec{{Name: "hang"}}, fn: func(ctx context.Context, _ ToolCall) (ToolResult, error) {
		<-ctx.Done()
		return ToolResult{}, ctx.Err()
	}}
	src := EventSourceFunc(func(ctx context.Context, emit EventSink) error {
		emit(ctx, Event{Kind: EventExternal, Obs: Observation{EndpointID: "u", EventID: "e1", Text: "go"}})
		<-ctx.Done()
		return nil
	})
	eng, err := New(Deps{
		Config:   Config{BotID: "b1", ActionTimeout: 80 * time.Millisecond},
		Store:    newMemStore(),
		Sources:  map[string]EventSource{"test": src},
		Models:   map[string]Model{"default": model},
		Toolsets: map[string]Toolset{"local": ts},
		Program:  prog,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- eng.Run(ctx) }()
	select {
	case <-doneThink:
	case <-ctx.Done():
		t.Fatal("timed out waiting for second think")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawTimeout.Load() {
		t.Fatal("expected timed out tool result fed back to think")
	}
}
