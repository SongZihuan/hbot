package botcore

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

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/todo"
)

type memStore struct {
	mu        sync.Mutex
	nextMsgID int64
	msgs      []llmcontract.Message
	sum       *storecontract.TimelineSummary

	memories map[string]string

	nextTodo  int64
	todos     map[string]storecontract.TodoItem
	todoOrder []string
	dedup     map[string]struct{}
	listErr   error
	listCalls atomic.Int32
}

func newMemStore() *memStore {
	return &memStore{
		memories: make(map[string]string),
		todos:    make(map[string]storecontract.TodoItem),
		dedup:    make(map[string]struct{}),
	}
}

func (m *memStore) AppendTimeline(_ context.Context, msg storecontract.TimelineMessage) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextMsgID++
	llmMsg := storeMessageToLLM(msg)
	llmMsg.ID = m.nextMsgID
	m.msgs = append(m.msgs, llmMsg)
	return llmMsg.ID, nil
}

func (m *memStore) ListActiveTimeline(_ context.Context, limit int) ([]storecontract.TimelineMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.msgs
	if limit > 0 && len(src) > limit {
		src = src[len(src)-limit:]
	}
	out := make([]storecontract.TimelineMessage, len(src))
	for i, msg := range src {
		out[i] = llmMessageToStore(msg)
	}
	return out, nil
}

func (m *memStore) CompactTimeline(_ context.Context, upToID int64, sum storecontract.TimelineSummary) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := sum
	m.sum = &cp
	var kept []llmcontract.Message
	for _, msg := range m.msgs {
		if msg.ID > upToID {
			kept = append(kept, msg)
		}
	}
	m.msgs = kept
	return nil
}

func (m *memStore) LoadSummary(_ context.Context) (*storecontract.TimelineSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sum, nil
}

func (m *memStore) nextIDLocked() string {
	for {
		m.nextTodo++
		id := fmt.Sprintf("T%d", m.nextTodo)
		if _, exists := m.todos[id]; !exists {
			return id
		}
	}
}

func (m *memStore) EnqueueObservation(_ context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if obs.EventID != "" {
		k := obs.EndpointID + ":" + obs.EventID
		if _, ok := m.dedup[k]; ok {
			return storecontract.TodoItem{}, false, nil
		}
		m.dedup[k] = struct{}{}
	}
	id := m.nextIDLocked()
	now := obs.Timestamp
	if now.IsZero() {
		now = time.Now().UTC()
	}
	detail := obs.Text
	if len(obs.RawData) > 0 {
		detail = string(obs.RawData)
	}
	item := storecontract.TodoItem{
		ID:        id,
		Title:     obs.Text,
		Detail:    detail,
		Source:    obs.EndpointID,
		EventName: obs.EventName,
		EventID:   obs.EventID,
		Status:    storecontract.TodoPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	m.todos[id] = item
	m.todoOrder = append(m.todoOrder, id)
	return item, true, nil
}

func (m *memStore) CreateTodo(_ context.Context, in storecontract.TodoCreateInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(in.Title) == "" {
		return storecontract.TodoItem{}, errors.New("title is required")
	}
	id := strings.TrimSpace(in.ID)
	if id != "" {
		if _, exists := m.todos[id]; exists {
			return storecontract.TodoItem{}, fmt.Errorf("todo %q already exists", id)
		}
	} else {
		id = m.nextIDLocked()
	}
	src := in.Source
	if src == "" {
		src = "self"
	}
	now := time.Now().UTC()
	item := storecontract.TodoItem{ID: id, Title: in.Title, Detail: in.Detail, Source: src, Status: storecontract.TodoPending, CreatedAt: now, UpdatedAt: now}
	m.todos[id] = item
	m.todoOrder = append(m.todoOrder, id)
	return item, nil
}

func (m *memStore) UpdateTodo(_ context.Context, in storecontract.TodoUpdateInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.todos[in.ID]
	if !ok {
		return storecontract.TodoItem{}, fmt.Errorf("%w: todo %q", storecontract.ErrNotFound, in.ID)
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending", in.ID)
	}
	if in.Title != nil {
		item.Title = *in.Title
	}
	if in.Detail != nil {
		item.Detail = *in.Detail
	}
	item.UpdatedAt = time.Now().UTC()
	m.todos[in.ID] = item
	return item, nil
}

func (m *memStore) ResolveTodo(_ context.Context, in storecontract.TodoResolveInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.todos[in.ID]
	if !ok {
		return storecontract.TodoItem{}, fmt.Errorf("%w: todo %q", storecontract.ErrNotFound, in.ID)
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending", in.ID)
	}
	item.Status = in.Status
	item.Resolution = in.Resolution
	item.UpdatedAt = time.Now().UTC()
	m.todos[in.ID] = item
	return item, nil
}

func (m *memStore) GetTodo(_ context.Context, id string) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.todos[id]
	if !ok {
		return storecontract.TodoItem{}, fmt.Errorf("%w: todo %q", storecontract.ErrNotFound, id)
	}
	return item, nil
}

func (m *memStore) ListTodos(_ context.Context, status storecontract.TodoStatus) ([]storecontract.TodoItem, error) {
	m.listCalls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []storecontract.TodoItem
	for _, id := range m.todoOrder {
		it := m.todos[id]
		if status == "" || it.Status == status {
			out = append(out, it)
		}
	}
	return out, nil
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

func (m *memStore) EditMemory(_ context.Context, in storecontract.MemoryEditInput) (string, error) {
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

func (m *memStore) SearchMemory(_ context.Context, query string, _ int) ([]storecontract.MemoryHit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var hits []storecontract.MemoryHit
	for k, v := range m.memories {
		if strings.Contains(v, query) {
			hits = append(hits, storecontract.MemoryHit{Name: k, Score: 1, Content: v})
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

type funcModel struct {
	fn func(context.Context, llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error)
}

func (m funcModel) Generate(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	return m.fn(ctx, req)
}

type funcToolset struct {
	specs []llmcontract.ToolSpec
	fn    func(context.Context, llmcontract.ToolCall) (llmcontract.ToolResult, error)
}

func (t funcToolset) ListTools() []llmcontract.ToolSpec { return t.specs }
func (t funcToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	return t.fn(ctx, call)
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

// 验证：队列不空时持续唤醒直到办完/放弃/推迟；队列清空后阻塞不忙轮询；后台事件能再次唤醒。
func TestSyncLoopKeepsWakingBlocksWhenEmptyAndWakesOnEvent(t *testing.T) {
	st := newMemStore()
	st.memories["AGENTS.md"] = "Always verify facts."
	t1, _ := st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "complete me"})
	t2, _ := st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T2", Title: "abandon me"})
	t3, _ := st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T3", Title: "defer me"})

	var calls atomic.Int32
	var sawMemSnap atomic.Bool
	var sawWokenEvent atomic.Bool

	model := funcModel{fn: func(_ context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		if strings.Contains(req.System, "Always verify facts.") {
			sawMemSnap.Store(true)
		}
		switch calls.Add(1) {
		case 1:
			// 纯文本输出不会移出队列，主循环必须继续唤醒。
			return &llmcontract.ThinkResponse{Content: "thinking without resolving"}, nil
		case 2:
			// 只读 todo__list 也不会移出队列。
			return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{{ID: "l1", Name: todo.ToolList}}}, nil
		case 3:
			// 分别通过三种结局清空 T1、T2、T3。
			return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
				{ID: "r1", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"` + t1.ID + `","notes":"ok"}`)},
				{ID: "r2", Name: todo.ToolAbandon, Arguments: json.RawMessage(`{"id":"` + t2.ID + `","reason":"nope"}`)},
				{ID: "r3", Name: todo.ToolDefer, Arguments: json.RawMessage(`{"id":"` + t3.ID + `","after":"30m","reason":"later"}`)},
			}}, nil
		default:
			for _, msg := range req.Messages {
				if msg.Role == llmcontract.RoleUser && strings.Contains(msg.Content, "wake-after-sleep") {
					sawWokenEvent.Store(true)
					return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
						{ID: "r4", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T4"}`)},
					}}, nil
				}
			}
			return &llmcontract.ThinkResponse{Content: "unexpected"}, nil
		}
	}}

	obsCh := make(chan mcpcontract.Observation, 1)
	src := mcpcontract.EventSourceFunc(func(ctx context.Context, emit mcpcontract.ObservationSink) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case obs := <-obsCh:
				emit(ctx, obs)
			}
		}
	})

	cronStore := cron.NewMemStore(st)
	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-loop", retryBackoff: 5 * time.Millisecond},
		timeline: st,
		todo:     st,
		cron:     cronStore,
		memory:   st,
		sources:  map[string]mcpcontract.EventSource{"src": src},
		model:    model,
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool { return calls.Load() >= 3 }, "expected 3 calls to clear queue")
	// 给主循环进入 waitWake 的时间，然后采样确认不会忙轮询。
	time.Sleep(50 * time.Millisecond)
	listBefore := st.listCalls.Load()
	modelBefore := calls.Load()
	time.Sleep(150 * time.Millisecond)
	if st.listCalls.Load() != listBefore || calls.Load() != modelBefore {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("eng.run: %v", err)
		}
		t.Fatalf("expected idle loop blocked without polling: list %d->%d model %d->%d",
			listBefore, st.listCalls.Load(), modelBefore, calls.Load())
	}

	// 后台投递新事件，主循环应被立即唤醒。
	obsCh <- mcpcontract.Observation{EndpointID: "im", EventID: "e-wake", EventName: "msg", Text: "wake-after-sleep"}
	waitUntil(t, 2*time.Second, func() bool { return sawWokenEvent.Load() && calls.Load() >= 4 }, "expected wake on new event")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}
	if !sawMemSnap.Load() {
		t.Fatal("expected AGENTS.md snapshot injected")
	}
	crons, err := cronStore.ListCrons(context.Background(), storecontract.CronPending)
	if err != nil || len(crons) != 1 || crons[0].ID != cron.DeferCronID(t3.ID) || crons[0].TodoID != t3.ID {
		t.Fatalf("expected deferred cron entry for %s, got %+v err=%v", t3.ID, crons, err)
	}
	if g, _ := st.GetTodo(context.Background(), "T1"); g.Status != storecontract.TodoDone {
		t.Fatalf("expected T1 done, got %+v", g)
	}
	if g, _ := st.GetTodo(context.Background(), "T2"); g.Status != storecontract.TodoAbandoned {
		t.Fatalf("expected T2 abandoned, got %+v", g)
	}
	if g, _ := st.GetTodo(context.Background(), "T3"); g.Status != storecontract.TodoDeferred {
		t.Fatalf("expected T3 deferred, got %+v", g)
	}
}

// 验证：同一步内的工具严格按序串行执行，且结果按 tool_call_id 顺序配对落盘。
func TestSyncLoopExecutesToolsSeriallyInOrder(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "serial"})

	var mu sync.Mutex
	var events []string
	var inFlight atomic.Int32
	var sawOverlap atomic.Bool

	model := funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
			{ID: "c1", Name: "op__step1"},
			{ID: "c2", Name: "op__step2"},
			{ID: "c3", Name: "op__step3"},
			{ID: "c4", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
		}}, nil
	}}
	opTS := funcToolset{
		specs: []llmcontract.ToolSpec{{Name: "op__step1"}, {Name: "op__step2"}, {Name: "op__step3"}},
		fn: func(_ context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			if inFlight.Add(1) > 1 {
				sawOverlap.Store(true)
			}
			mu.Lock()
			events = append(events, "start:"+call.Name)
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			events = append(events, "end:"+call.Name)
			mu.Unlock()
			inFlight.Add(-1)
			return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "ok:" + call.ID}, nil
		},
	}

	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-serial"},
		timeline: st,
		todo:     st,
		model:    model,
		toolsets: map[string]toolset{"op": opTS},
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool {
		g, _ := st.GetTodo(context.Background(), "T1")
		return g.Status == storecontract.TodoDone
	}, "expected T1 completed")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}

	if sawOverlap.Load() {
		t.Fatalf("tools executed concurrently: %v", events)
	}
	want := []string{
		"start:op__step1", "end:op__step1",
		"start:op__step2", "end:op__step2",
		"start:op__step3", "end:op__step3",
	}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected tool execution order: got %v want %v", events, want)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.msgs) != 6 || st.msgs[0].Role != llmcontract.RoleUser || !strings.Contains(st.msgs[0].Content, "id=T1") ||
		st.msgs[1].Role != llmcontract.RoleAssistant {
		t.Fatalf("expected pending todo snapshot + 1 assistant + 4 tool results, got %+v", st.msgs)
	}
	for i, wantID := range []string{"c1", "c2", "c3", "c4"} {
		tr := st.msgs[i+2].ToolResult
		if tr == nil || tr.ToolCallID != wantID {
			t.Fatalf("tool result %d mismatch: got %+v want %s", i, tr, wantID)
		}
	}
}

// 验证：思考期间新到的待办不会丢失，并会在后续思考中被处理。
func TestSyncLoopRetainsTodosArrivingDuringThink(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "first"})

	think1Entered := make(chan struct{})
	releaseThink1 := make(chan struct{})
	var sawSecond atomic.Bool
	var calls atomic.Int32

	model := funcModel{fn: func(_ context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		n := calls.Add(1)
		if n == 1 {
			close(think1Entered)
			<-releaseThink1
			return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
				{ID: "c1", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
			}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == llmcontract.RoleUser && strings.Contains(m.Content, "during-think-event") {
				sawSecond.Store(true)
				return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
					{ID: "c2", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T2"}`)},
				}}, nil
			}
		}
		return &llmcontract.ThinkResponse{Content: "missing event"}, nil
	}}

	emitCh := make(chan mcpcontract.Observation, 1)
	src := mcpcontract.EventSourceFunc(func(ctx context.Context, emit mcpcontract.ObservationSink) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case obs := <-emitCh:
				emit(ctx, obs)
			}
		}
	})

	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-during"},
		timeline: st,
		todo:     st,
		sources:  map[string]mcpcontract.EventSource{"src": src},
		model:    model,
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	<-think1Entered
	emitCh <- mcpcontract.Observation{EndpointID: "im", EventID: "e-mid", EventName: "msg", Text: "during-think-event"}
	waitUntil(t, 2*time.Second, func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return len(st.todos) == 2
	}, "expected second todo persisted during think")
	close(releaseThink1)

	waitUntil(t, 2*time.Second, func() bool { return sawSecond.Load() && calls.Load() >= 2 }, "expected second think to process arriving todo")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}
}

// 验证：启动时恢复全部持久化待办（>50 条）；加载失败直接报错不静默忽略。
func TestSyncLoopRecoversAllTodosAndFailsOnStartupLoadError(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	for i := 1; i <= 65; i++ {
		_, err := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: fmt.Sprintf("T%d", i), Title: fmt.Sprintf("item-%d", i)})
		if err != nil {
			t.Fatalf("CreateTodo %d: %v", i, err)
		}
	}

	var calls atomic.Int32
	model := funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		calls.Add(1)
		// 每轮直接通过 todo__list 获取全部并一次完成所有 pending。
		pending, _ := st.ListTodos(ctx, storecontract.TodoPending)
		var tcs []llmcontract.ToolCall
		for i, item := range pending {
			tcs = append(tcs, llmcontract.ToolCall{
				ID:        fmt.Sprintf("done-%d-%d", calls.Load(), i),
				Name:      todo.ToolComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &llmcontract.ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := newRunner(runnerDeps{cfg: runnerConfig{botID: "b-65"}, timeline: st, todo: st, model: model})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.run(runCtx) }()

	waitUntil(t, 3*time.Second, func() bool {
		left, _ := st.ListTodos(ctx, storecontract.TodoPending)
		return len(left) == 0
	}, "expected all 65 persisted todos recovered and completed")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}

	// 启动加载失败必须直接返回错误，不能静默忽略积压。
	failStore := newMemStore()
	failStore.listErr = errors.New("db corrupted")
	engFail, err := newRunner(runnerDeps{cfg: runnerConfig{botID: "b-fail"}, timeline: failStore, todo: failStore, model: model})
	if err != nil {
		t.Fatalf("newRunner fail: %v", err)
	}
	if err := engFail.run(ctx); err == nil || !strings.Contains(err.Error(), "db corrupted") {
		t.Fatalf("expected startup load error, got %v", err)
	}
}

// 验证：思考失败时保留待办并退避重试，恢复后仍能正常处理。
func TestSyncLoopRetriesAfterThinkFailure(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "survive error"})

	var calls atomic.Int32
	model := funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		if calls.Add(1) <= 2 {
			return nil, errors.New("temporary outage")
		}
		return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
			{ID: "c1", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
		}}, nil
	}}

	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-retry", retryBackoff: 5 * time.Millisecond},
		timeline: st,
		todo:     st,
		model:    model,
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool {
		g, _ := st.GetTodo(context.Background(), "T1")
		return g.Status == storecontract.TodoDone
	}, "expected todo completed after think retries")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 think attempts, got %d", calls.Load())
	}
}

func TestTimeoutPolicyValidationAndRegistrationErrors(t *testing.T) {
	cases := []struct {
		name   string
		policy llmcontract.ToolTimeoutPolicy
	}{
		{"both zero", llmcontract.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: 0, DefaultBackground: 0, MaxBackground: 0}},
		{"fg negative one", llmcontract.ToolTimeoutPolicy{DefaultForeground: -1, MaxForeground: time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"max fg negative", llmcontract.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: -time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"bg negative two", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: -2, MaxBackground: -1}},
		{"max bg negative two", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: time.Second, MaxBackground: -2}},
		{"fg exceeds max", llmcontract.ToolTimeoutPolicy{DefaultForeground: 2 * time.Second, MaxForeground: time.Second, DefaultBackground: 0, MaxBackground: 0}},
		{"bg exceeds max", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: 2 * time.Second, MaxBackground: time.Second}},
		{"bg unlimited exceeds finite max", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: llmcontract.BackgroundTimeoutUnlimited, MaxBackground: time.Minute}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemStore()
			p := tc.policy
			_, err := newRunner(runnerDeps{
				cfg:      runnerConfig{botID: "b-invalid"},
				timeline: st,
				todo:     st,
				model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
				toolsets: map[string]toolset{"bad": funcToolset{
					specs: []llmcontract.ToolSpec{{Name: "bad__op", Timeout: &p}},
					fn:    func(_ context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) { return llmcontract.ToolResult{ToolCallID: c.ID}, nil },
				}},
			})
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
		})
	}

	// maxBackgroundJobs < 0 也在 newRunner 时拒绝。
	st := newMemStore()
	if _, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-neg-max", maxBackgroundJobs: -1},
		timeline: st,
		todo:     st,
		model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
	}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for negative maxBackgroundJobs, got %v", err)
	}
}

func TestTodoCompleteAndAbandonCancelLinkedCronsOnly(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	cronStore := cron.NewMemStore(st)
	cronMgr := cron.New(cronStore, cron.Options{CancelTimeout: time.Minute, RetryBackoff: 5 * time.Millisecond})
	svc := todo.New(st, nil)
	coord := &todoCoordinatorToolset{todo: svc, cron: cronMgr, fgTimeout: time.Minute}

	tDone, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "done task"})
	tAbandon, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "abandon task"})
	future := time.Now().UTC().Add(time.Hour)
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "defer-todo-T1", FireAt: future, Reason: "defer T1", TodoID: tDone.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "linked-T2", FireAt: future, Reason: "linked T2", TodoID: tAbandon.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "independent", FireAt: future, Reason: "keep me"})

	res, _ := coord.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T1"}`)})
	if res.IsError {
		t.Fatalf("todo__complete: %+v", res)
	}
	res, _ = coord.Call(ctx, llmcontract.ToolCall{ID: "c2", Name: todo.ToolAbandon, Arguments: json.RawMessage(`{"id":"T2","reason":"no longer needed"}`)})
	if res.IsError {
		t.Fatalf("todo__abandon: %+v", res)
	}
	pending, _ := cronStore.ListCrons(ctx, storecontract.CronPending)
	if len(pending) != 1 || pending[0].ID != "independent" {
		t.Fatalf("expected only independent cron pending, got %+v", pending)
	}
}
