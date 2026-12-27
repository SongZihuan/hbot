package core

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SongZihuan/hbot/contract"
)

type scriptModel struct {
	mu    sync.Mutex
	calls int
	fn    func(ctx context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error)
}

func (m *scriptModel) Generate(ctx context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	m.mu.Lock()
	m.calls++
	step := m.calls
	m.mu.Unlock()
	return m.fn(ctx, step, req)
}

func (m *scriptModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type fakeHub struct {
	tools  []contract.ToolSpec
	events chan IncomingEvent
	callFn func(ctx context.Context, name string, args []byte) (contract.ToolResult, error)
}

func (h *fakeHub) Start(_ context.Context) error  { return nil }
func (h *fakeHub) ListTools() []contract.ToolSpec { return h.tools }
func (h *fakeHub) CallTool(ctx context.Context, name string, args []byte) (contract.ToolResult, error) {
	if h.callFn == nil {
		return contract.ToolResult{Name: name, Content: "ok"}, nil
	}
	return h.callFn(ctx, name, args)
}
func (h *fakeHub) Events() <-chan IncomingEvent { return h.events }
func (h *fakeHub) Close() error                 { return nil }

type fakeMemoryStore struct {
	mu       sync.Mutex
	nextID   int64
	timeline []contract.Message
	summary  *contract.TimelineSummary
	inbox    []contract.InboxEvent
	seen     map[string]bool
	cursors  map[string]string
	hooks    map[string]contract.HookSpec
	routines map[string]contract.RoutineSpec
}

func newFakeMemoryStore() *fakeMemoryStore {
	return &fakeMemoryStore{
		seen:     make(map[string]bool),
		cursors:  make(map[string]string),
		hooks:    make(map[string]contract.HookSpec),
		routines: make(map[string]contract.RoutineSpec),
	}
}

func (s *fakeMemoryStore) AppendTimeline(_ context.Context, msg contract.Message) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	msg.ID = s.nextID
	s.timeline = append(s.timeline, msg)
	return msg.ID, nil
}

func (s *fakeMemoryStore) ListActiveTimeline(_ context.Context, limit int) ([]contract.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs := s.timeline
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := make([]contract.Message, len(msgs))
	copy(out, msgs)
	return out, nil
}

func (s *fakeMemoryStore) CompactTimeline(_ context.Context, upToID int64, summary contract.TimelineSummary) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]contract.Message, 0, len(s.timeline))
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

func (s *fakeMemoryStore) LoadSummary(_ context.Context) (*contract.TimelineSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.summary == nil {
		return nil, nil
	}
	cp := *s.summary
	return &cp, nil
}

func (s *fakeMemoryStore) EnqueueInbox(_ context.Context, ev contract.InboxEvent) (int64, bool, error) {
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
	ev.Status = contract.InboxUnread
	s.inbox = append(s.inbox, ev)
	return ev.ID, true, nil
}

func (s *fakeMemoryStore) ListInbox(_ context.Context, status contract.InboxStatus, limit int) ([]contract.InboxEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []contract.InboxEvent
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

func (s *fakeMemoryStore) MarkInboxRead(_ context.Context, ids []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	for i := range s.inbox {
		if set[s.inbox[i].ID] {
			s.inbox[i].Status = contract.InboxRead
		}
	}
	return nil
}

func (s *fakeMemoryStore) RecordInboxFailure(_ context.Context, ids []int64, errMsg string, maxAttempts int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	for i := range s.inbox {
		if !set[s.inbox[i].ID] || s.inbox[i].Status == contract.InboxRead {
			continue
		}
		s.inbox[i].Attempts++
		s.inbox[i].LastError = errMsg
		if maxAttempts > 0 && s.inbox[i].Attempts >= maxAttempts {
			s.inbox[i].Status = contract.InboxDead
		}
	}
	return nil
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

func (s *fakeMemoryStore) PutHook(_ context.Context, h contract.HookSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks[h.ID] = h
	return nil
}

func (s *fakeMemoryStore) DeleteHook(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hooks, id)
	return nil
}

func (s *fakeMemoryStore) ListHooks(_ context.Context, slot contract.HookSlot) ([]contract.HookSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []contract.HookSpec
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

func (s *fakeMemoryStore) PutRoutine(_ context.Context, r contract.RoutineSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routines[r.Name] = r
	return nil
}

func (s *fakeMemoryStore) DeleteRoutine(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.routines, name)
	return nil
}

func (s *fakeMemoryStore) ListRoutines(_ context.Context) ([]contract.RoutineSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []contract.RoutineSpec
	for _, r := range s.routines {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *fakeMemoryStore) Close() error { return nil }

func TestEngineToolLoopAndSleepGate(t *testing.T) {
	ctx := context.Background()
	store := newFakeMemoryStore()

	var sawGateReminder bool
	model := &scriptModel{
		fn: func(_ context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			switch step {
			case 1:
				return &contract.ModelResponse{
					ToolCalls:  []contract.ToolCall{{ID: "c1", Name: "ep__fail", Arguments: json.RawMessage(`{}`)}},
					Usage:      contract.Usage{TotalTokens: 10},
					StopReason: contract.StopReasonToolUse,
				}, nil
			case 2:
				last := req.Messages[len(req.Messages)-1]
				if last.ToolResult == nil || !last.ToolResult.IsError {
					t.Fatalf("expected error ToolResult, got %+v", last)
				}
				// Attempt to sleep WITHOUT calling inbox__mark_read -> must be rejected!
				return &contract.ModelResponse{
					Content:    "trying to sleep early",
					Usage:      contract.Usage{TotalTokens: 10},
					StopReason: contract.StopReasonEndTurn,
				}, nil
			case 3:
				last := req.Messages[len(req.Messages)-1]
				if !strings.Contains(last.Content, "inbox__mark_read") {
					t.Fatalf("expected sleep gate reminder, got %q", last.Content)
				}
				sawGateReminder = true
				return &contract.ModelResponse{
					ToolCalls:  []contract.ToolCall{{ID: "c2", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1]}`)}},
					Usage:      contract.Usage{TotalTokens: 5},
					StopReason: contract.StopReasonToolUse,
				}, nil
			default:
				return &contract.ModelResponse{
					Content:    "done sleeping",
					Usage:      contract.Usage{TotalTokens: 5},
					StopReason: contract.StopReasonEndTurn,
				}, nil
			}
		},
	}

	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__fail"}},
		callFn: func(_ context.Context, _ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{}, errors.New("boom")
		},
	}

	eng := NewEngine(EngineDeps{
		Config: EngineConfig{MaxSteps: 6, MaxTokens: 100},
		Model:  model,
		Memory: store,
		Hub:    hub,
	})
	ev := IncomingEvent{
		EndpointID: "ep",
		EventID:    "e1",
		EventName:  "msg",
		Cursor:     "5",
		Text:       "try it",
		Timestamp:  time.Now().UTC(),
	}
	if err := eng.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if !sawGateReminder {
		t.Fatal("expected sleep gate to reject unacknowledged event")
	}
	if model.callCount() != 4 {
		t.Fatalf("expected 4 model calls, got %d", model.callCount())
	}

	// Duplicate event should be skipped.
	if err := eng.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent dup: %v", err)
	}
	if model.callCount() != 4 {
		t.Fatalf("expected dup event skipped, got %d model calls", model.callCount())
	}

	cur, err := store.GetEventCursor(ctx, "ep", "msg")
	if err != nil || cur != "5" {
		t.Fatalf("expected cursor 5, got %q err=%v", cur, err)
	}
	readItems, _ := store.ListInbox(ctx, contract.InboxRead, 10)
	if len(readItems) != 1 || readItems[0].ID != 1 {
		t.Fatalf("expected inbox item 1 marked read, got %+v", readItems)
	}
}

func TestEngineHooksBeforeSystemWakeAndSleep(t *testing.T) {
	ctx := context.Background()
	store := newFakeMemoryStore()
	sleepCheckCalls := 0
	var gotSearchArgs string

	hub := &fakeHub{
		tools: []contract.ToolSpec{
			{Name: "notes__read"},
			{Name: "notes__search"},
			{Name: "board__check"},
			{Name: "broken__hook"},
		},
		callFn: func(_ context.Context, name string, args []byte) (contract.ToolResult, error) {
			switch name {
			case "notes__read":
				return contract.ToolResult{Name: name, Content: "AGENTS RULE: always verify"}, nil
			case "notes__search":
				gotSearchArgs = string(args)
				return contract.ToolResult{Name: name, Content: "found note about quotes"}, nil
			case "board__check":
				sleepCheckCalls++
				if sleepCheckCalls == 1 {
					return contract.ToolResult{Name: name, Content: "Task T1 is still unclosed"}, nil
				}
				return contract.ToolResult{Name: name, Content: ""}, nil
			case "broken__hook":
				return contract.ToolResult{}, errors.New("hook down")
			default:
				return contract.ToolResult{Name: name, Content: "ok"}, nil
			}
		},
	}

	var sawSystem, sawWake, sawSleepReject bool
	model := &scriptModel{
		fn: func(_ context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if strings.Contains(req.System, "AGENTS RULE: always verify") {
				sawSystem = true
			}
			// before_system must NOT leak event text.
			if strings.Contains(req.System, `say "hi"`) {
				t.Fatalf("event text leaked into System prompt: %s", req.System)
			}
			if step == 1 {
				if strings.Contains(req.Messages[0].Content, "found note about quotes") &&
					strings.Contains(req.Messages[0].Content, "hook down") {
					sawWake = true
				}
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{{ID: "m1", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1]}`)}},
				}, nil
			}
			if step == 2 {
				// First sleep attempt -> rejected by board__check before_sleep hook.
				return &contract.ModelResponse{Content: "done?"}, nil
			}
			if strings.Contains(req.Messages[len(req.Messages)-1].Content, "Task T1 is still unclosed") {
				sawSleepReject = true
			}
			return &contract.ModelResponse{Content: "all closed"}, nil
		},
	}

	eng := NewEngine(EngineDeps{
		Config: EngineConfig{
			BotID: "b1",
			DefaultHooks: []contract.HookSpec{
				{ID: "sys_agents", Slot: contract.HookBeforeSystem, Tool: "notes__read", ArgsTemplate: json.RawMessage(`{"names":["AGENTS.md"]}`), Order: 1},
				{ID: "wake_notes", Slot: contract.HookBeforeWake, Tool: "notes__search", ArgsTemplate: json.RawMessage(`{"query":"{{event.text}}"}`), Order: 1},
				{ID: "wake_bad", Slot: contract.HookBeforeWake, Tool: "broken__hook", ArgsTemplate: json.RawMessage(`{}`), Order: 2},
				{ID: "sleep_board", Slot: contract.HookBeforeSleep, Tool: "board__check", ArgsTemplate: json.RawMessage(`{}`), Order: 1},
			},
		},
		Model:  model,
		Memory: store,
		Hub:    hub,
	})

	err := eng.HandleEvent(ctx, IncomingEvent{
		EndpointID: "ep",
		EventID:    "e-hook",
		EventName:  "msg",
		Text:       `say "hi"`,
	})
	if err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if !sawSystem || !sawWake || !sawSleepReject {
		t.Fatalf("expected system=%v wake=%v sleepReject=%v", sawSystem, sawWake, sawSleepReject)
	}
	// Verify JSON escaping in rendered args template.
	var parsed map[string]string
	if err := json.Unmarshal([]byte(gotSearchArgs), &parsed); err != nil || parsed["query"] != `say "hi"` {
		t.Fatalf("expected safely escaped query JSON, got %q (err=%v)", gotSearchArgs, err)
	}
}

func TestEngineRoutinesDefineCallAndMount(t *testing.T) {
	ctx := context.Background()
	store := newFakeMemoryStore()
	hub := &fakeHub{
		tools: []contract.ToolSpec{
			{Name: "clock__now"},
			{Name: "board__list"},
		},
		callFn: func(_ context.Context, name string, _ []byte) (contract.ToolResult, error) {
			switch name {
			case "clock__now":
				return contract.ToolResult{Name: name, Content: "2026-12-28T01:00:00Z"}, nil
			case "board__list":
				return contract.ToolResult{Name: name, Content: `[{"id":"T1","title":"ship"}]`}, nil
			default:
				return contract.ToolResult{Name: name, Content: "ok"}, nil
			}
		},
	}

	var sawRoutineInTools, sawWakeBrief bool
	model := &scriptModel{
		fn: func(_ context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			switch step {
			case 1:
				defArgs := `{"name":"wake_brief","description":"brief","steps":[{"id":"t","tool":"clock__now","args":{}},{"id":"b","tool":"board__list","args":{}}],"output_template":"NOW={{steps.t}} TASK={{steps.b.0.id}}"}`
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{
						{ID: "r1", Name: "routines__define", Arguments: json.RawMessage(defArgs)},
						{ID: "m1", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1]}`)},
					},
				}, nil
			case 2:
				for _, tool := range req.Tools {
					if tool.Name == "routine__wake_brief" {
						sawRoutineInTools = true
					}
				}
				mountArgs := `{"id":"wake_r","slot":"before_wake","tool":"routine__wake_brief","args_template":{},"order":1}`
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{
						{ID: "h1", Name: "hooks__mount", Arguments: json.RawMessage(mountArgs)},
					},
				}, nil
			case 3:
				return &contract.ModelResponse{Content: "configured"}, nil
			case 4:
				if strings.Contains(req.Messages[len(req.Messages)-1].Content, "NOW=2026-12-28T01:00:00Z TASK=T1") {
					sawWakeBrief = true
				}
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{{ID: "m2", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[9]}`)}},
				}, nil
			default:
				return &contract.ModelResponse{Content: "ok"}, nil
			}
		},
	}

	eng := NewEngine(EngineDeps{
		Config: EngineConfig{BotID: "b1"},
		Model:  model,
		Memory: store,
		Hub:    hub,
	})
	if err := eng.HandleEvent(ctx, IncomingEvent{EndpointID: "ep", EventID: "e1", EventName: "msg", Text: "setup"}); err != nil {
		t.Fatalf("event 1: %v", err)
	}
	if err := eng.HandleEvent(ctx, IncomingEvent{EndpointID: "ep", EventID: "e2", EventName: "msg", Text: "next"}); err != nil {
		t.Fatalf("event 2: %v", err)
	}
	if !sawRoutineInTools || !sawWakeBrief {
		t.Fatalf("expected sawRoutineInTools=%v sawWakeBrief=%v", sawRoutineInTools, sawWakeBrief)
	}

	// Verify recursion guard blocks self-loop routine.
	if err := eng.routines.Put(ctx, contract.RoutineSpec{
		Name:  "self_loop",
		Steps: []contract.RoutineStep{{ID: "s1", Tool: "routine__self_loop", Args: json.RawMessage(`{}`)}},
	}); err != nil {
		t.Fatalf("Put self_loop: %v", err)
	}
	res, err := eng.callAnyTool(ctx, "routine__self_loop", []byte(`{}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Content, "recursion depth limit") {
		t.Fatalf("expected recursion guard error, got %+v err=%v", res, err)
	}
}

type staticTriage struct {
	action TriageAction
}

func (s staticTriage) Triage(_ context.Context, _ TriageInput) (TriageAction, error) {
	return s.action, nil
}

func TestEngineActorInterruptAndInject(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	toolStarted := make(chan struct{}, 1)
	sawInterruptedTool := make(chan bool, 1)
	sawUrgent := make(chan bool, 1)

	hub := &fakeHub{
		tools:  []contract.ToolSpec{{Name: "slow__op"}},
		events: make(chan IncomingEvent, 10),
		callFn: func(tCtx context.Context, name string, _ []byte) (contract.ToolResult, error) {
			if name == "slow__op" {
				toolStarted <- struct{}{}
				<-tCtx.Done()
				return contract.ToolResult{}, tCtx.Err()
			}
			return contract.ToolResult{Name: name, Content: "ok"}, nil
		},
	}

	var mu sync.Mutex
	stepNum := 0
	model := &scriptModel{
		fn: func(_ context.Context, _ int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			mu.Lock()
			stepNum++
			sn := stepNum
			mu.Unlock()
			if sn == 1 {
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{{ID: "s1", Name: "slow__op", Arguments: json.RawMessage(`{}`)}},
				}, nil
			}
			for _, m := range req.Messages {
				if m.ToolResult != nil && m.ToolResult.IsError && strings.Contains(m.ToolResult.Content, "interrupted") {
					select {
					case sawInterruptedTool <- true:
					default:
					}
				}
				if strings.Contains(m.Content, "STOP NOW") {
					select {
					case sawUrgent <- true:
					default:
					}
				}
			}
			if sn == 2 {
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{
						{ID: "m1", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1,2]}`)},
					},
				}, nil
			}
			return &contract.ModelResponse{Content: "stopped cleanly"}, nil
		},
	}

	triage := staticTriage{action: TriageNextTurn}
	dynTriage := &funcTriage{fn: func(_ context.Context, in TriageInput) (TriageAction, error) {
		if strings.Contains(in.Event.Text, "STOP NOW") {
			return TriageInterrupt, nil
		}
		return triage.action, nil
	}}

	eng := NewEngine(EngineDeps{
		Config: EngineConfig{BotID: "b1", InterruptGrace: 50 * time.Millisecond},
		Model:  model,
		Hub:    hub,
		Triage: dynTriage,
	})
	runDone := make(chan error, 1)
	go func() { runDone <- eng.Run(ctx) }()

	hub.events <- IncomingEvent{EndpointID: "ep", EventID: "e1", EventName: "msg", Text: "start slow"}
	select {
	case <-toolStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow__op to start")
	}
	// Send urgent interrupt while tool is blocked.
	hub.events <- IncomingEvent{EndpointID: "ep", EventID: "e2", EventName: "msg", Text: "STOP NOW"}

	select {
	case <-sawInterruptedTool:
	case <-time.After(2 * time.Second):
		t.Fatal("expected tool interruption warning in model context")
	}
	select {
	case <-sawUrgent:
	case <-time.After(2 * time.Second):
		t.Fatal("expected urgent event folded into model context")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

type funcTriage struct {
	fn func(ctx context.Context, in TriageInput) (TriageAction, error)
}

func (f *funcTriage) Triage(ctx context.Context, in TriageInput) (TriageAction, error) {
	return f.fn(ctx, in)
}

func TestEngineBudgetExceededAndOutputTruncation(t *testing.T) {
	longUTF8 := strings.Repeat("你", 100) // 300 bytes
	trunc := TruncateUTF8(longUTF8, 10)
	if !utf8.ValidString(trunc) || !strings.Contains(trunc, "truncated") {
		t.Fatalf("expected valid UTF-8 truncated output, got %q", trunc)
	}

	model := &scriptModel{
		fn: func(_ context.Context, _ int, _ contract.ModelRequest) (*contract.ModelResponse, error) {
			return &contract.ModelResponse{
				ToolCalls:  []contract.ToolCall{{ID: "c", Name: "ep__noop"}},
				StopReason: contract.StopReasonToolUse,
			}, nil
		},
	}
	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__noop"}},
		callFn: func(_ context.Context, _ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{Content: longUTF8}, nil
		},
	}
	eng := NewEngine(EngineDeps{
		Config: EngineConfig{MaxSteps: 2, MaxToolOutputBytes: 30},
		Model:  model,
		Hub:    hub,
	})
	err := eng.HandleEvent(context.Background(), IncomingEvent{Text: "loop forever"})
	if !errors.Is(err, contract.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	unread, _ := eng.listInbox(context.Background(), contract.InboxUnread, 10)
	if len(unread) != 1 || unread[0].Attempts != 1 {
		t.Fatalf("expected failed event kept unread with attempts=1, got %+v", unread)
	}
}

func TestEngineTimelineCompaction(t *testing.T) {
	store := newFakeMemoryStore()
	for i := 0; i < 6; i++ {
		_, _ = store.AppendTimeline(context.Background(), contract.Message{Role: contract.RoleUser, Content: "old"})
	}
	var compactedCalled bool
	model := &scriptModel{
		fn: func(_ context.Context, _ int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if strings.Contains(req.System, "Summarize the following earlier timeline") {
				compactedCalled = true
				return &contract.ModelResponse{Content: "summary of older items"}, nil
			}
			for _, t := range req.Tools {
				if t.Name == "inbox__mark_read" {
					if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "inbox_id=") {
						break
					}
					return &contract.ModelResponse{
						ToolCalls: []contract.ToolCall{{ID: "m", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[7]}`)}},
					}, nil
				}
			}
			return &contract.ModelResponse{Content: "ok"}, nil
		},
	}
	eng := NewEngine(EngineDeps{
		Config: EngineConfig{CompactThreshold: 4, TimelineLimit: 20},
		Model:  model,
		Memory: store,
	})
	if err := eng.HandleEvent(context.Background(), IncomingEvent{EndpointID: "ep", EventID: "e1", EventName: "msg", Text: "trigger"}); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if !compactedCalled {
		t.Fatal("expected timeline compaction to run")
	}
	sum, _ := store.LoadSummary(context.Background())
	if sum == nil || sum.Summary != "summary of older items" {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestModelTriageParsingAndFallback(t *testing.T) {
	triageModel := &scriptModel{
		fn: func(_ context.Context, step int, _ contract.ModelRequest) (*contract.ModelResponse, error) {
			if step == 1 {
				return &contract.ModelResponse{Content: "```json\n{\"action\":\"interrupt\"}\n```"}, nil
			}
			return &contract.ModelResponse{Content: "not-valid-action"}, nil
		},
	}
	tr := NewModelTriage(triageModel)
	act, err := tr.Triage(context.Background(), TriageInput{EngineBusy: true, Event: IncomingEvent{Text: "stop"}})
	if err != nil || act != TriageInterrupt {
		t.Fatalf("expected interrupt, got %q err=%v", act, err)
	}
	act2, err := tr.Triage(context.Background(), TriageInput{EngineBusy: false, Event: IncomingEvent{Text: "hi"}})
	if err != nil || act2 != TriageNextTurn {
		t.Fatalf("expected fallback next_turn, got %q err=%v", act2, err)
	}
}

func TestSanitizeTimelineMessagesSelfHealsInterleavedAndMissingTools(t *testing.T) {
	raw := []contract.Message{
		// Leading orphan tool message must be dropped.
		{Role: contract.RoleTool, ToolResult: &contract.ToolResult{ToolCallID: "orphan", Name: "x", Content: "bad"}},
		// Interleaved user message between parallel tool responses.
		{Role: contract.RoleAssistant, ToolCalls: []contract.ToolCall{
			{ID: "tc1", Name: "t1"},
			{ID: "tc2", Name: "t2"},
		}},
		{Role: contract.RoleTool, ToolResult: &contract.ToolResult{ToolCallID: "tc1", Name: "t1", Content: "r1"}},
		{Role: contract.RoleUser, Content: "mid-turn inject"},
		{Role: contract.RoleTool, ToolResult: &contract.ToolResult{ToolCallID: "tc2", Name: "t2", Content: "r2"}},
		// Missing tool response after crash must be synthesized.
		{Role: contract.RoleAssistant, ToolCalls: []contract.ToolCall{
			{ID: "tc3", Name: "t3"},
			{ID: "tc4", Name: "t4"},
		}},
		{Role: contract.RoleTool, ToolResult: &contract.ToolResult{ToolCallID: "tc3", Name: "t3", Content: "r3"}},
	}

	got := sanitizeTimelineMessages(raw)
	if len(got) != 7 {
		t.Fatalf("expected 7 sanitized messages, got %d: %+v", len(got), got)
	}
	if got[0].Role != contract.RoleAssistant ||
		got[1].Role != contract.RoleTool || got[1].ToolResult.ToolCallID != "tc1" ||
		got[2].Role != contract.RoleTool || got[2].ToolResult.ToolCallID != "tc2" ||
		got[3].Role != contract.RoleUser || got[3].Content != "mid-turn inject" ||
		got[4].Role != contract.RoleAssistant ||
		got[5].Role != contract.RoleTool || got[5].ToolResult.ToolCallID != "tc3" ||
		got[6].Role != contract.RoleTool || got[6].ToolResult.ToolCallID != "tc4" || !got[6].ToolResult.IsError {
		t.Fatalf("unexpected sanitized sequence: %+v", got)
	}
}

func TestEngineMidTurnInjectDoesNotBreakParallelToolCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var eng *Engine
	var mu sync.Mutex
	var step2Messages []contract.Message
	done := make(chan struct{}, 1)

	hub := &fakeHub{
		tools: []contract.ToolSpec{
			{Name: "t__one"},
			{Name: "t__two"},
		},
		events: make(chan IncomingEvent, 10),
		callFn: func(_ context.Context, name string, _ []byte) (contract.ToolResult, error) {
			if name == "t__one" {
				// Inject a new event RIGHT WHILE tc1 is executing inside a parallel batch.
				_ = eng.IngestEvent(ctx, IncomingEvent{
					EndpointID: "ep",
					EventID:    "e-inject",
					EventName:  "msg",
					Text:       "wait actually cancel A",
				})
			}
			return contract.ToolResult{Name: name, Content: "done:" + name}, nil
		},
	}

	model := &scriptModel{
		fn: func(_ context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if step == 1 {
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{
						{ID: "tc1", Name: "t__one", Arguments: json.RawMessage(`{}`)},
						{ID: "tc2", Name: "t__two", Arguments: json.RawMessage(`{}`)},
					},
				}, nil
			}
			if step == 2 {
				mu.Lock()
				step2Messages = append([]contract.Message(nil), req.Messages...)
				mu.Unlock()
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{
						{ID: "m1", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1,2]}`)},
					},
				}, nil
			}
			select {
			case done <- struct{}{}:
			default:
			}
			return &contract.ModelResponse{Content: "all good"}, nil
		},
	}

	eng = NewEngine(EngineDeps{
		Config: EngineConfig{BotID: "b1"},
		Model:  model,
		Hub:    hub,
		Triage: staticTriage{action: TriageInject},
	})

	runDone := make(chan error, 1)
	go func() { runDone <- eng.Run(ctx) }()

	hub.events <- IncomingEvent{EndpointID: "ep", EventID: "e1", EventName: "msg", Text: "do A and B"}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for turn completion")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	msgs := step2Messages
	mu.Unlock()
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages in step 2 (user, asst[tc1,tc2], tool(tc1), tool(tc2), user(inject)), got %d: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != contract.RoleAssistant || len(msgs[1].ToolCalls) != 2 ||
		msgs[2].Role != contract.RoleTool || msgs[2].ToolResult.ToolCallID != "tc1" ||
		msgs[3].Role != contract.RoleTool || msgs[3].ToolResult.ToolCallID != "tc2" ||
		msgs[4].Role != contract.RoleUser || !strings.Contains(msgs[4].Content, "wait actually cancel A") {
		t.Fatalf("invalid message adjacency in step 2: %+v", msgs)
	}
}

func TestEngineStepBudgetSoftLandingReminder(t *testing.T) {
	var sawWarning bool
	model := &scriptModel{
		fn: func(_ context.Context, step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if step <= 3 {
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{{ID: "c", Name: "ep__noop", Arguments: json.RawMessage(`{}`)}},
				}, nil
			}
			if step == 4 {
				last := req.Messages[len(req.Messages)-1]
				if last.Role == contract.RoleUser && strings.Contains(last.Content, "[budget warning]") && strings.Contains(last.Content, "2 step(s) remaining") {
					sawWarning = true
				}
				return &contract.ModelResponse{
					ToolCalls: []contract.ToolCall{{ID: "m", Name: "inbox__mark_read", Arguments: json.RawMessage(`{"event_ids":[1]}`)}},
				}, nil
			}
			return &contract.ModelResponse{Content: "wrapped up cleanly"}, nil
		},
	}
	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__noop"}},
	}
	eng := NewEngine(EngineDeps{
		Config: EngineConfig{BotID: "b1", MaxSteps: 5},
		Model:  model,
		Hub:    hub,
	})
	if err := eng.HandleEvent(context.Background(), IncomingEvent{EndpointID: "ep", EventID: "e-wrap", EventName: "msg", Text: "big task"}); err != nil {
		t.Fatalf("expected clean wrap-up before hitting max steps, got %v", err)
	}
	if !sawWarning {
		t.Fatal("expected [budget warning] with 2 step(s) remaining on step 4")
	}
}
