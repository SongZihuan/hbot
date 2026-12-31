package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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

	memories map[string]string
	nextTodo int64
	todos    map[string]TodoItem
}

func newMemStore() *memStore {
	return &memStore{
		rows:     make(map[int64]InboxRecord),
		dedup:    make(map[string]struct{}),
		memories: make(map[string]string),
		todos:    make(map[string]TodoItem),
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

func (m *memStore) ReadMemory(_ context.Context, name string, names []string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := append([]string(nil), names...)
	if name != "" {
		all = append([]string{name}, all...)
	}
	var out []string
	for _, n := range all {
		if v, ok := m.memories[n]; ok {
			out = append(out, v)
		}
	}
	return strings.Join(out, "\n\n"), nil
}

func (m *memStore) WriteMemory(_ context.Context, name, content string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memories[name] = content
	return "wrote " + name, nil
}

func (m *memStore) EditMemory(_ context.Context, in MemoryEditInput) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orig, ok := m.memories[in.Name]
	if !ok {
		return "", errors.New("not found")
	}
	m.memories[in.Name] = strings.Replace(orig, in.OldText, in.NewText, 1)
	return "edited " + in.Name, nil
}

func (m *memStore) AppendMemory(_ context.Context, name, content string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memories[name] = m.memories[name] + "\n" + content
	return "appended " + name, nil
}

func (m *memStore) SearchMemory(_ context.Context, query string, _ int) ([]MemoryHit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var hits []MemoryHit
	for k, v := range m.memories {
		if strings.Contains(v, query) {
			hits = append(hits, MemoryHit{Name: k, Score: 1, Content: v})
		}
	}
	return hits, nil
}

func (m *memStore) ListMemory(_ context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.memories))
	for k := range m.memories {
		names = append(names, k)
	}
	sort.Strings(names)
	return names, nil
}

func (m *memStore) DeleteMemory(_ context.Context, name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.memories, name)
	return "deleted " + name, nil
}

func (m *memStore) CreateTodo(_ context.Context, in TodoCreateInput) (TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextTodo++
	id := in.ID
	if id == "" {
		id = fmt.Sprintf("T%d", m.nextTodo)
	}
	st := in.Status
	if st == "" {
		st = "doing"
	}
	item := TodoItem{ID: id, Title: in.Title, Status: st, WaitingFor: in.WaitingFor, NotifyTarget: in.NotifyTarget, Notes: in.Notes}
	m.todos[id] = item
	return item, nil
}

func (m *memStore) UpdateTodo(_ context.Context, in TodoUpdateInput) (TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.todos[in.ID]
	if !ok {
		return TodoItem{}, errors.New("not found")
	}
	if in.Title != nil {
		item.Title = *in.Title
	}
	if in.Status != nil {
		item.Status = *in.Status
	}
	if in.Notes != nil {
		item.Notes = *in.Notes
	}
	m.todos[item.ID] = item
	return item, nil
}

func (m *memStore) CompleteTodo(_ context.Context, id, notes string) (TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.todos[id]
	if !ok {
		return TodoItem{}, errors.New("not found")
	}
	item.Status = "done"
	if notes != "" {
		item.Notes = notes
	}
	m.todos[id] = item
	return item, nil
}

func (m *memStore) ListTodos(_ context.Context, status string) ([]TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []TodoItem
	for _, it := range m.todos {
		if status == "" || status == "active" {
			if it.Status != "done" {
				out = append(out, it)
			}
			continue
		}
		if status == "all" || it.Status == status {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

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

func TestEngineParallelToolsBarrierAndSnapshots(t *testing.T) {
	store := newMemStore()
	store.memories["AGENTS.md"] = "Always verify facts."
	store.memories["prefs.md"] = "Prefer concise replies."
	_, _ = store.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "Ship refactor", WaitingFor: "review"})

	var calls atomic.Int32
	var toolDone atomic.Int32
	var sawBarrier atomic.Bool
	var sawMemorySnap, sawTodoSnap atomic.Bool

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := calls.Add(1)
		if strings.Contains(req.System, "Always verify facts.") && strings.Contains(req.System, "prefs.md") {
			sawMemorySnap.Store(true)
		}
		if strings.Contains(req.System, "[T1] (doing) Ship refactor") && strings.Contains(req.System, "waiting_for=review") {
			sawTodoSnap.Store(true)
		}
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "c1", Name: "im__reply", Arguments: json.RawMessage(`{}`)},
				{ID: "c2", Name: "todo__create", Arguments: json.RawMessage(`{"title":"Follow up"}`)},
				{ID: "c3", Name: "memory__write", Arguments: json.RawMessage(`{"name":"notes.md","content":"saved"}`)},
			}}, nil
		}
		if n == 2 {
			store.mu.Lock()
			memSaved := store.memories["notes.md"] == "saved"
			todoSaved := len(store.todos) == 2
			store.mu.Unlock()
			if toolDone.Load() == 1 && memSaved && todoSaved {
				sawBarrier.Store(true)
			}
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "c4", Name: ToolInboxMarkRead, Arguments: json.RawMessage(`{"event_ids":[1]}`)},
			}}, nil
		}
		return &ThinkResponse{Content: "done"}, nil
	}}

	imTS := funcToolset{specs: []ToolSpec{{Name: "im__reply"}}, fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
		time.Sleep(30 * time.Millisecond)
		toolDone.Add(1)
		return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "sent"}, nil
	}}

	obsCh := make(chan Observation, 1)
	obsCh <- Observation{EndpointID: "im", EventID: "e1", EventName: "msg", Text: "go"}
	src := EventSourceFunc(func(ctx context.Context, emit EventSink) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case obs := <-obsCh:
				emit(ctx, Event{Kind: EventExternal, Obs: obs})
			}
		}
	})

	eng, err := New(Deps{
		Config:   Config{BotID: "b1"},
		Store:    store,
		Memory:   store,
		Todo:     store,
		Sources:  map[string]EventSource{"src": src},
		Model:    model,
		Toolsets: map[string]Toolset{"im": imTS},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if !sawMemorySnap.Load() || !sawTodoSnap.Load() {
		t.Fatalf("expected snapshots injected into system prompt, mem=%v todo=%v", sawMemorySnap.Load(), sawTodoSnap.Load())
	}
	if !sawBarrier.Load() {
		t.Fatalf("expected barrier to wait for all 3 tools before second think, toolDone=%d", toolDone.Load())
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.memories["notes.md"] != "saved" {
		t.Fatalf("expected memory__write persisted, got %q", store.memories["notes.md"])
	}
	if len(store.todos) != 2 {
		t.Fatalf("expected todo__create persisted, got %+v", store.todos)
	}
}

func TestEngineActionTimeoutAndSleepGate(t *testing.T) {
	store := newMemStore()
	var calls atomic.Int32
	var sawTimeoutResult, sawGateNote atomic.Bool

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		for _, m := range req.Messages {
			if m.ToolResult != nil && strings.Contains(m.ToolResult.Content, "interrupted/timed out") {
				sawTimeoutResult.Store(true)
			}
			if m.Role == RoleUser && strings.Contains(m.Content, SleepGateMarker) {
				sawGateNote.Store(true)
			}
		}
		switch calls.Add(1) {
		case 1:
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "slow-1", Name: "hang__tool"}}}, nil
		default:
			// 故意不调用 inbox__mark_read，验证休眠门禁最多驳回 maxSleepGateRejects 次后停止。
			return &ThinkResponse{Content: "trying to sleep"}, nil
		}
	}}
	hangTS := funcToolset{specs: []ToolSpec{{Name: "hang__tool"}}, fn: func(ctx context.Context, c ToolCall) (ToolResult, error) {
		<-ctx.Done()
		return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "cancelled", IsError: true}, ctx.Err()
	}}
	src := EventSourceFunc(func(ctx context.Context, emit EventSink) error {
		emit(ctx, Event{Kind: EventExternal, Obs: Observation{EndpointID: "im", EventID: "e1", EventName: "msg", Text: "run"}})
		<-ctx.Done()
		return nil
	})

	eng, err := New(Deps{
		Config:   Config{BotID: "b2", ActionTimeout: 80 * time.Millisecond},
		Store:    store,
		Sources:  map[string]EventSource{"src": src},
		Model:    model,
		Toolsets: map[string]Toolset{"hang": hangTS},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if !sawTimeoutResult.Load() {
		t.Fatal("expected action timeout synthetic tool result")
	}
	if !sawGateNote.Load() {
		t.Fatal("expected sleep gate note injected when unread remains")
	}
	// 1(tool) + 1(try sleep) + 2(rejected retries) = 4 total calls.
	if got := calls.Load(); got != 4 {
		t.Fatalf("expected exactly 4 think calls (2 sleep gate rejections), got %d", got)
	}
}

func TestEngineRejectsConcurrentRunAndAllowsRestart(t *testing.T) {
	store := newMemStore()
	var runSeq atomic.Int32
	var thinkCalls atomic.Int32
	started1 := make(chan struct{})
	handled2 := make(chan struct{})

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		thinkCalls.Add(1)
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "second-run-event") {
				select {
				case <-handled2:
				default:
					close(handled2)
				}
			}
		}
		return &ThinkResponse{Content: "ok"}, nil
	}}
	src := EventSourceFunc(func(ctx context.Context, emit EventSink) error {
		seq := runSeq.Add(1)
		if seq == 1 {
			close(started1)
			<-ctx.Done()
			return nil
		}
		emit(ctx, Event{
			Kind: EventExternal,
			Obs: Observation{
				EndpointID: "im",
				EventID:    "e-second",
				EventName:  "msg",
				Text:       "second-run-event",
			},
		})
		<-ctx.Done()
		return nil
	})

	eng, err := New(Deps{
		Config:  Config{BotID: "b-reentry"},
		Store:   store,
		Sources: map[string]EventSource{"src": src},
		Model:   model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() { done1 <- eng.Run(ctx1) }()

	select {
	case <-started1:
	case <-time.After(2 * time.Second):
		cancel1()
		t.Fatal("first Run did not start event source in time")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if err := eng.Run(ctx2); !errors.Is(err, ErrAlreadyRunning) {
		cancel1()
		if runErr := <-done1; runErr != nil {
			t.Errorf("first Run exited with error: %v", runErr)
		}
		t.Fatalf("expected ErrAlreadyRunning for concurrent Run, got %v", err)
	}

	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("first Run exited with error: %v", err)
	}

	done2 := make(chan error, 1)
	go func() { done2 <- eng.Run(ctx2) }()

	select {
	case <-handled2:
	case <-time.After(2 * time.Second):
		cancel2()
		if runErr := <-done2; runErr != nil {
			t.Errorf("second Run exited with error: %v", runErr)
		}
		t.Fatal("second sequential Run did not process fresh event in time")
	}

	cancel2()
	if err := <-done2; err != nil {
		t.Fatalf("second Run exited with error: %v", err)
	}
	if thinkCalls.Load() < 1 {
		t.Fatalf("expected at least 1 think call during restart, got %d", thinkCalls.Load())
	}
}
