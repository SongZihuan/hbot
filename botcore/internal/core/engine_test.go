package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

type scriptModel struct {
	mu    sync.Mutex
	calls int
	fn    func(step int, req contract.ModelRequest) (*contract.ModelResponse, error)
}

func (m *scriptModel) Generate(_ context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	m.mu.Lock()
	m.calls++
	step := m.calls
	m.mu.Unlock()
	return m.fn(step, req)
}

func (m *scriptModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type fakeHub struct {
	tools  []contract.ToolSpec
	events chan IncomingEvent
	callFn func(name string, args []byte) (contract.ToolResult, error)
}

func (h *fakeHub) Start(_ context.Context) error  { return nil }
func (h *fakeHub) ListTools() []contract.ToolSpec { return h.tools }
func (h *fakeHub) CallTool(_ context.Context, name string, args []byte) (contract.ToolResult, error) {
	return h.callFn(name, args)
}
func (h *fakeHub) Events() <-chan IncomingEvent { return h.events }
func (h *fakeHub) Close() error                 { return nil }

type fakeMemoryStore struct {
	mu          sync.Mutex
	messages    map[string][]contract.Message
	checkpoints map[string]contract.Checkpoint
	memories    map[string]contract.MemoryEntry
	cursors     map[string]string
	seen        map[string]bool
}

func newFakeMemoryStore() *fakeMemoryStore {
	return &fakeMemoryStore{
		messages:    make(map[string][]contract.Message),
		checkpoints: make(map[string]contract.Checkpoint),
		memories:    make(map[string]contract.MemoryEntry),
		cursors:     make(map[string]string),
		seen:        make(map[string]bool),
	}
}

func (s *fakeMemoryStore) AppendMessage(_ context.Context, sessionID string, msg contract.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages[sessionID] = append(s.messages[sessionID], msg)
	return nil
}

func (s *fakeMemoryStore) ListMessages(_ context.Context, sessionID string, limit int) ([]contract.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := s.messages[sessionID]
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]contract.Message, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (s *fakeMemoryStore) SaveCheckpoint(_ context.Context, cp contract.Checkpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkpoints[cp.SessionID] = cp
	return nil
}

func (s *fakeMemoryStore) LoadCheckpoint(_ context.Context, sessionID string) (*contract.Checkpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.checkpoints[sessionID]
	if !ok {
		return nil, nil
	}
	copyCP := cp
	return &copyCP, nil
}

func (s *fakeMemoryStore) PutMemory(_ context.Context, entry contract.MemoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.memories[entry.Key] = entry
	return nil
}

func (s *fakeMemoryStore) SearchMemory(_ context.Context, query string, limit int) ([]contract.MemoryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []contract.MemoryEntry
	for _, entry := range s.memories {
		if query == "" || strings.Contains(entry.Content, query) || strings.Contains(entry.Title, query) {
			out = append(out, entry)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *fakeMemoryStore) GetEventCursor(_ context.Context, endpointID, eventName string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursors[endpointID+"\x00"+eventName], nil
}

func (s *fakeMemoryStore) SaveEventCursor(_ context.Context, cursor contract.EventCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[cursor.EndpointID+"\x00"+cursor.EventName] = cursor.Cursor
	return nil
}

func (s *fakeMemoryStore) MarkEventSeen(_ context.Context, endpointID, eventID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := endpointID + "\x00" + eventID
	if s.seen[key] {
		return false, nil
	}
	s.seen[key] = true
	return true, nil
}

func (s *fakeMemoryStore) Close() error { return nil }

func TestEngineToolLoopAndDedup(t *testing.T) {
	ctx := context.Background()
	store := newFakeMemoryStore()

	model := &scriptModel{
		fn: func(step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if step == 1 {
				return &contract.ModelResponse{
					ToolCalls:  []contract.ToolCall{{ID: "c1", Name: "ep__fail", Arguments: json.RawMessage(`{}`)}},
					Usage:      contract.Usage{TotalTokens: 10},
					StopReason: contract.StopReasonToolUse,
				}, nil
			}
			// Tool error should be fed back to model cleanly.
			last := req.Messages[len(req.Messages)-1]
			if last.ToolResult == nil || !last.ToolResult.IsError {
				t.Fatalf("expected error ToolResult, got %+v", last)
			}
			return &contract.ModelResponse{
				Content:    "recovered",
				Usage:      contract.Usage{TotalTokens: 15},
				StopReason: contract.StopReasonEndTurn,
			}, nil
		},
	}

	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__fail"}},
		callFn: func(_ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{}, errors.New("boom")
		},
	}

	eng := NewEngine(EngineDeps{
		Config: EngineConfig{MaxSteps: 4, MaxTokens: 100},
		Model:  model,
		Memory: store,
		Hub:    hub,
	})
	ev := IncomingEvent{
		EndpointID: "ep",
		EventID:    "e1",
		EventName:  "msg",
		Cursor:     "5",
		SessionID:  "ep:s1",
		Text:       "try it",
		Timestamp:  time.Now().UTC(),
	}
	if err := eng.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if model.callCount() != 2 {
		t.Fatalf("expected 2 model calls, got %d", model.callCount())
	}

	// Duplicate event should be skipped.
	if err := eng.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent dup: %v", err)
	}
	if model.callCount() != 2 {
		t.Fatalf("expected dup event skipped, got %d model calls", model.callCount())
	}

	cur, err := store.GetEventCursor(ctx, "ep", "msg")
	if err != nil || cur != "5" {
		t.Fatalf("expected cursor 5, got %q err=%v", cur, err)
	}
}

func TestEngineBudgetExceeded(t *testing.T) {
	model := &scriptModel{
		fn: func(_ int, _ contract.ModelRequest) (*contract.ModelResponse, error) {
			return &contract.ModelResponse{
				ToolCalls:  []contract.ToolCall{{ID: "c", Name: "ep__noop"}},
				StopReason: contract.StopReasonToolUse,
			}, nil
		},
	}
	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__noop"}},
		callFn: func(_ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{Content: "ok"}, nil
		},
	}
	eng := NewEngine(EngineDeps{
		Config: EngineConfig{MaxSteps: 2},
		Model:  model,
		Hub:    hub,
	})
	err := eng.HandleEvent(context.Background(), IncomingEvent{Text: "loop forever"})
	if !errors.Is(err, contract.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
}

func TestEngineRunAndListTools(t *testing.T) {
	evCh := make(chan IncomingEvent, 1)
	handled := make(chan struct{}, 1)
	model := &scriptModel{
		fn: func(_ int, _ contract.ModelRequest) (*contract.ModelResponse, error) {
			handled <- struct{}{}
			return &contract.ModelResponse{
				Content:    "ok",
				Usage:      contract.Usage{TotalTokens: 3},
				StopReason: contract.StopReasonEndTurn,
			}, nil
		},
	}
	hub := &fakeHub{
		tools:  []contract.ToolSpec{{Name: "ep__ping"}},
		events: evCh,
	}
	eng := NewEngine(EngineDeps{
		Config: EngineConfig{BotID: "bot-1"},
		Model:  model,
		Hub:    hub,
	})

	tools := eng.ListTools()
	if len(tools) != 1 || tools[0].Name != "ep__ping" {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- eng.Run(ctx) }()

	evCh <- IncomingEvent{EndpointID: "ep", EventID: "evt-run-1", EventName: "msg", Text: "hello"}
	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Engine.Run to handle event")
	}

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Engine.Run returned error: %v", err)
	}
}
