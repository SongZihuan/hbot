package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// todoBlock 截取消息中指定待办 ID 对应的段落，直到下一条待办或文本结尾。
func todoBlock(content, id string) string {
	marker := "[todo id=" + id
	start := strings.Index(content, marker)
	if start < 0 {
		return ""
	}
	rest := content[start:]
	next := strings.Index(rest[len(marker):], "\n[todo id=")
	if next < 0 {
		return rest
	}
	return rest[:len(marker)+next]
}

// lastUserContent 返回请求中最后一条 user 消息文本。
func lastUserContent(req ThinkRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == RoleUser {
			return req.Messages[i].Content
		}
	}
	return ""
}

// TestUnhandledTodoRetainedAndRemindedNextRound 验证：
// 未处理待办保留在队列中并在下一轮带明确提醒；已完成待办不再提醒；新入队待办首轮不误报提醒。
func TestUnhandledTodoRetainedAndRemindedNextRound(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T1", Title: "finish-first"})
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T2", Title: "keep-pending"})

	var calls atomic.Int32
	var mu sync.Mutex
	var roundViews []string
	var sawT4 atomic.Bool

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		view := lastUserContent(req)
		mu.Lock()
		roundViews = append(roundViews, view)
		mu.Unlock()
		switch calls.Add(1) {
		case 1:
			// 完成 T1，故意不处理 T2，并在本轮结束前新增 T3。
			_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T3", Title: "fresh-in-round-2"})
			return &ThinkResponse{
				Content: "only completing T1",
				ToolCalls: []ToolCall{
					{ID: "c1", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
				},
			}, nil
		case 2:
			// 仅完成 T3，继续不处理 T2。
			return &ThinkResponse{
				Content: "only completing T3",
				ToolCalls: []ToolCall{
					{ID: "c2", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T3"}`)},
				},
			}, nil
		case 3:
			// 完成 T2，清空队列。
			return &ThinkResponse{
				ToolCalls: []ToolCall{
					{ID: "c3", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T2"}`)},
				},
			}, nil
		default:
			if strings.Contains(view, "after-clear") {
				sawT4.Store(true)
			}
			return &ThinkResponse{
				ToolCalls: []ToolCall{
					{ID: "c4", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T4"}`)},
				},
			}, nil
		}
	}}

	obsCh := make(chan Observation, 1)
	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case obs := <-obsCh:
				emit(ctx, obs)
			}
		}
	})

	eng, err := New(Deps{
		Config:   Config{BotID: "b-remind", RetryBackoff: 5 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Sources:  map[string]EventSource{"src": src},
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()

	waitUntil(t, 2*time.Second, func() bool {
		left, _ := st.ListTodos(ctx, TodoPending)
		return len(left) == 0 && calls.Load() >= 3
	}, "expected first 3 rounds completed")

	obsCh <- Observation{EndpointID: "im", EventID: "e-after", EventName: "msg", Text: "after-clear"}
	waitUntil(t, 2*time.Second, func() bool {
		left, _ := st.ListTodos(ctx, TodoPending)
		return sawT4.Load() && len(left) == 0
	}, "expected T4 processed after queue cleared")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(roundViews) != 4 {
		t.Fatalf("expected 4 rounds, got %d", len(roundViews))
	}
	// 第 1 轮：T1、T2 均首次唤醒，不带提醒。
	if strings.Contains(roundViews[0], unhandledTodoReminder) {
		t.Fatalf("round 1 must not contain reminder: %q", roundViews[0])
	}
	// 第 2 轮：T1 已完成不在列表中；T2 带提醒；新到的 T3 不带提醒。
	if strings.Contains(roundViews[1], "[todo id=T1]") {
		t.Fatalf("round 2 must not contain completed T1: %q", roundViews[1])
	}
	if !strings.Contains(todoBlock(roundViews[1], "T2"), unhandledTodoReminder) {
		t.Fatalf("round 2 must remind unhandled T2: %q", roundViews[1])
	}
	if strings.Contains(todoBlock(roundViews[1], "T3"), unhandledTodoReminder) {
		t.Fatalf("round 2 must not remind fresh T3: %q", roundViews[1])
	}
	// 第 3 轮：T3 已完成不在列表中；T2 持续未处理仍带提醒。
	if strings.Contains(roundViews[2], "[todo id=T3]") {
		t.Fatalf("round 3 must not contain completed T3: %q", roundViews[2])
	}
	if !strings.Contains(todoBlock(roundViews[2], "T2"), unhandledTodoReminder) {
		t.Fatalf("round 3 must keep reminding T2: %q", roundViews[2])
	}
	// 第 4 轮：清空后的新待办 T4 不带提醒。
	if strings.Contains(roundViews[3], unhandledTodoReminder) {
		t.Fatalf("round 4 must not contain stale reminder: %q", roundViews[3])
	}
}

// TestUnhandledTodoNoWakeLimitNoDeadLetter 验证：
// 同一待办连续多轮未处理时既不丢弃、不转死信，也没有唤醒次数上限或待办退避。
func TestUnhandledTodoNoWakeLimitNoDeadLetter(t *testing.T) {
	const totalRounds = 12
	ctx := context.Background()
	st := newMemStore()
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T1", Title: "persistent-task"})

	var calls atomic.Int32
	var mu sync.Mutex
	var remindedRounds int

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := calls.Add(1)
		view := lastUserContent(req)
		if !strings.Contains(view, "[todo id=T1") {
			t.Errorf("round %d lost T1 from prompt: %q", n, view)
		}
		if n > 1 {
			if strings.Contains(todoBlock(view, "T1"), unhandledTodoReminder) {
				mu.Lock()
				remindedRounds++
				mu.Unlock()
			} else {
				t.Errorf("round %d missing reminder for T1: %q", n, view)
			}
		}
		if n < totalRounds {
			return &ThinkResponse{Content: "still thinking"}, nil
		}
		return &ThinkResponse{ToolCalls: []ToolCall{
			{ID: "done-final", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
		}}, nil
	}}

	// 把系统错误退避设成 5 秒，若错误地给未处理待办加了退避，测试必然超时失败。
	eng, err := New(Deps{
		Config:   Config{BotID: "b-nolimit", RetryBackoff: 5 * time.Second},
		Timeline: st,
		Todo:     st,
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()

	waitUntil(t, 2*time.Second, func() bool {
		g, _ := st.GetTodo(ctx, "T1")
		return g.Status == TodoDone
	}, "expected T1 completed after 12 rounds without wake limit, dead-letter, or todo backoff")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if calls.Load() != totalRounds {
		t.Fatalf("expected %d rounds, got %d", totalRounds, calls.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if remindedRounds != totalRounds-1 {
		t.Fatalf("expected %d reminded rounds, got %d", totalRounds-1, remindedRounds)
	}
}

// TestUnhandledTodoNotRemindedAfterStepError 验证：
// 首轮思考失败重试不误带提醒；已有提醒的待办遇思考失败重试后提醒不丢失。
func TestUnhandledTodoNotRemindedAfterStepError(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T1", Title: "survive-errors"})

	var calls atomic.Int32
	var mu sync.Mutex
	var views []string

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := calls.Add(1)
		mu.Lock()
		views = append(views, lastUserContent(req))
		mu.Unlock()
		switch n {
		case 1:
			return nil, errors.New("temporary llm error")
		case 2:
			return &ThinkResponse{Content: "leaving T1 unhandled"}, nil
		case 3:
			return nil, errors.New("temporary llm error after reminder")
		default:
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "c-done", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
			}}, nil
		}
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-err-remind", RetryBackoff: 5 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()

	waitUntil(t, 2*time.Second, func() bool {
		g, _ := st.GetTodo(ctx, "T1")
		return g.Status == TodoDone
	}, "expected T1 completed")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(views) != 4 {
		t.Fatalf("expected 4 calls, got %d", len(views))
	}
	if strings.Contains(views[0], unhandledTodoReminder) || strings.Contains(views[1], unhandledTodoReminder) {
		t.Fatalf("must not remind before first successful round: v0=%q v1=%q", views[0], views[1])
	}
	if !strings.Contains(views[2], unhandledTodoReminder) || !strings.Contains(views[3], unhandledTodoReminder) {
		t.Fatalf("must keep reminder across step error retry: v2=%q v3=%q", views[2], views[3])
	}
}

// TestTodoDeferredByCronClearedAndRewokenWithoutReminder 验证：
// 通过 todo__defer 或 cron__schedule + todo__complete 延后后，当前待办被清掉，到点由 cron 重新唤醒且不带未处理提醒。
func TestTodoDeferredByCronClearedAndRewokenWithoutReminder(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T1", Title: "defer-via-tool"})
	_, _ = st.CreateTodo(ctx, TodoCreateInput{ID: "T2", Title: "defer-via-cron-and-complete"})

	var calls atomic.Int32
	var sawRound2Reminder atomic.Bool
	var sawRewake1, sawRewake2 atomic.Bool
	var rewakeHadReminder atomic.Bool

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		view := lastUserContent(req)
		switch calls.Add(1) {
		case 1:
			return &ThinkResponse{Content: "inspecting without resolving"}, nil
		case 2:
			if strings.Contains(todoBlock(view, "T1"), unhandledTodoReminder) &&
				strings.Contains(todoBlock(view, "T2"), unhandledTodoReminder) {
				sawRound2Reminder.Store(true)
			}
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "d1", Name: ToolTodoDefer, Arguments: json.RawMessage(`{"id":"T1","after":"120ms","reason":"cron-rewake-1"}`)},
				{ID: "s2", Name: ToolCronSchedule, Arguments: json.RawMessage(`{"id":"self-defer-t2","after":"120ms","reason":"cron-rewake-2"}`)},
				{ID: "c2", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T2","notes":"deferred via cron"}`)},
			}}, nil
		default:
			var tcs []ToolCall
			items, _ := st.ListTodos(ctx, TodoPending)
			for i, it := range items {
				block := todoBlock(view, it.ID)
				if strings.Contains(block, "cron-rewake-1") {
					sawRewake1.Store(true)
					if strings.Contains(block, unhandledTodoReminder) {
						rewakeHadReminder.Store(true)
					}
				}
				if strings.Contains(block, "cron-rewake-2") {
					sawRewake2.Store(true)
					if strings.Contains(block, unhandledTodoReminder) {
						rewakeHadReminder.Store(true)
					}
				}
				arg, _ := json.Marshal(map[string]string{"id": it.ID})
				tcs = append(tcs, ToolCall{ID: "ack-" + it.ID + "-" + string(rune('a'+i)), Name: ToolTodoComplete, Arguments: arg})
			}
			return &ThinkResponse{ToolCalls: tcs}, nil
		}
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-defer-cron", RetryBackoff: 5 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()

	waitUntil(t, 2*time.Second, func() bool {
		return sawRewake1.Load() && sawRewake2.Load()
	}, "expected both deferred todos rewoken by cron")
	waitUntil(t, 2*time.Second, func() bool {
		left, _ := st.ListTodos(ctx, TodoPending)
		return len(left) == 0
	}, "expected queue empty after completing cron wakeups")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if !sawRound2Reminder.Load() {
		t.Fatal("expected round 2 reminder for both unhandled todos before deferring")
	}
	if rewakeHadReminder.Load() {
		t.Fatal("fresh cron wakeup todo must not carry unhandled reminder")
	}
	if g, _ := st.GetTodo(ctx, "T1"); g.Status != TodoDeferred {
		t.Fatalf("expected T1 deferred, got %+v", g)
	}
	if g, _ := st.GetTodo(ctx, "T2"); g.Status != TodoDone {
		t.Fatalf("expected T2 done, got %+v", g)
	}
}
