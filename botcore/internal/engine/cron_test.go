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

func TestCronToolsValidationAndLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	cronStore := newMemCronStore(st)
	mgr := newCronManager(cronStore, time.Minute, 5*time.Millisecond, nil)

	// cron__now 返回合法 RFC3339 与星期。
	nowRes, err := mgr.Call(ctx, ToolCall{ID: "n1", Name: ToolCronNow})
	if err != nil || nowRes.IsError || !strings.Contains(nowRes.Content, "(") {
		t.Fatalf("cron__now unexpected: %+v err=%v", nowRes, err)
	}

	// 非法参数：缺 after/at、同时传 after/at、负时长、非法 RFC3339。
	badArgs := []string{
		`{"reason":"missing time"}`,
		`{"after":"5m","at":"2030-01-01T00:00:00Z"}`,
		`{"after":"-1s"}`,
		`{"at":"not-a-time"}`,
	}
	for i, raw := range badArgs {
		res, _ := mgr.Call(ctx, ToolCall{ID: "bad", Name: ToolCronSchedule, Arguments: json.RawMessage(raw)})
		if !res.IsError {
			t.Fatalf("case %d (%s): expected error, got %+v", i, raw, res)
		}
	}

	// 正常调度、覆盖同 ID pending、列表查询与取消。
	res, _ := mgr.Call(ctx, ToolCall{
		ID: "s1", Name: ToolCronSchedule,
		Arguments: json.RawMessage(`{"id":"job-1","after":"1h","reason":"first"}`),
	})
	if res.IsError {
		t.Fatalf("schedule s1: %+v", res)
	}
	res, _ = mgr.Call(ctx, ToolCall{
		ID: "s2", Name: ToolCronSchedule,
		Arguments: json.RawMessage(`{"id":"job-1","after":"2h","reason":"updated","payload":"{\"k\":1}"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "updated") {
		t.Fatalf("schedule overwrite s2: %+v", res)
	}
	listRes, _ := mgr.Call(ctx, ToolCall{ID: "l1", Name: ToolCronList})
	if listRes.IsError || !strings.Contains(listRes.Content, "job-1") || !strings.Contains(listRes.Content, "updated") {
		t.Fatalf("cron__list: %+v", listRes)
	}
	var listed []CronEntry
	if err := json.Unmarshal([]byte(listRes.Content), &listed); err != nil || len(listed) != 1 {
		t.Fatalf("expected 1 pending entry, got %+v err=%v", listed, err)
	}

	// 取消后不再处于 pending，重复取消报错。
	cancelRes, _ := mgr.Call(ctx, ToolCall{ID: "c1", Name: ToolCronCancel, Arguments: json.RawMessage(`{"id":"job-1"}`)})
	if cancelRes.IsError {
		t.Fatalf("cron__cancel: %+v", cancelRes)
	}
	cancelAgain, _ := mgr.Call(ctx, ToolCall{ID: "c2", Name: ToolCronCancel, Arguments: json.RawMessage(`{"id":"job-1"}`)})
	if !cancelAgain.IsError {
		t.Fatalf("expected error cancelling non-pending cron, got %+v", cancelAgain)
	}
	fireRes, err := cronStore.FireDueCrons(ctx, time.Now().UTC().Add(3*time.Hour))
	if err != nil || len(fireRes.Fired) != 0 || fireRes.NewlyNotified != 0 {
		t.Fatalf("cancelled cron must not fire: %+v err=%v", fireRes, err)
	}
}

func TestCronWakesIdleLoopOnceAndCancelledNeverFires(t *testing.T) {
	st := newMemStore()
	cronStore := newMemCronStore(st)
	var wokeCount atomic.Int32
	var sawCancelled atomic.Bool

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		var tcs []ToolCall
		for _, m := range req.Messages {
			if m.Role != RoleUser {
				continue
			}
			if strings.Contains(m.Content, "wake-now") {
				wokeCount.Add(1)
			}
			if strings.Contains(m.Content, "never-fire") {
				sawCancelled.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        "done-" + item.ID + "-" + string(rune('a'+i)),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-cron-wake", RetryBackoff: 5 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Cron:     cronStore,
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	// 等待主循环进入睡眠，再调度一条短定时与一条稍后取消的定时。
	time.Sleep(50 * time.Millisecond)
	_, err = eng.cron.schedule(ctx, CronScheduleInput{
		ID:     "fire-once",
		FireAt: time.Now().UTC().Add(40 * time.Millisecond),
		Reason: "wake-now",
	})
	if err != nil {
		t.Fatalf("schedule fire-once: %v", err)
	}
	_, err = eng.cron.schedule(ctx, CronScheduleInput{
		ID:     "cancel-me",
		FireAt: time.Now().UTC().Add(120 * time.Millisecond),
		Reason: "never-fire",
	})
	if err != nil {
		t.Fatalf("schedule cancel-me: %v", err)
	}
	if ok, err := eng.cron.cancel(ctx, "cancel-me"); err != nil || !ok {
		t.Fatalf("cancel cancel-me: ok=%v err=%v", ok, err)
	}

	waitUntil(t, 2*time.Second, func() bool { return wokeCount.Load() >= 1 }, "expected sleeping loop woken by cron")
	time.Sleep(180 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	if wokeCount.Load() != 1 {
		t.Fatalf("expected exactly 1 wakeup todo, got %d", wokeCount.Load())
	}
	if sawCancelled.Load() {
		t.Fatal("cancelled cron must never fire")
	}
	all, _ := st.ListTodos(context.Background(), "")
	var cronTodos int
	for _, it := range all {
		if it.Source == cronSource {
			cronTodos++
		}
	}
	if cronTodos != 1 {
		t.Fatalf("expected exactly 1 cron todo persisted, got %d (%+v)", cronTodos, all)
	}
}

func TestCronTriggersUrgentThinkingDuringForegroundTool(t *testing.T) {
	st := newMemStore()
	cronStore := newMemCronStore(st)
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "start fg tool"})

	toolStarted := make(chan struct{})
	var startOnce sync.Once
	releaseTool := make(chan struct{})
	var step atomic.Int32
	var sawReceipt atomic.Bool
	var sawCronUrgent atomic.Bool

	slowTS := funcToolset{
		specs: []ToolSpec{{Name: "ext__slow_bg"}},
		fn: func(ctx context.Context, c ToolCall) (ToolResult, error) {
			startOnce.Do(func() { close(toolStarted) })
			select {
			case <-releaseTool:
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "slow-bg-ok"}, nil
			case <-ctx.Done():
				return ToolResult{}, ctx.Err()
			}
		},
	}

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "slow-1", Name: "ext__slow_bg"}}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == RoleTool && m.ToolResult != nil && m.ToolResult.ToolCallID == "slow-1" && strings.Contains(m.ToolResult.Content, `"status":"running"`) {
				sawReceipt.Store(true)
			}
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent-cron-fire") {
				sawCronUrgent.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for _, it := range pending {
			tcs = append(tcs, ToolCall{ID: "ack-" + it.ID, Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"` + it.ID + `"}`)})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-cron-urgent", ActionTimeout: 5 * time.Second, RetryBackoff: 5 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Cron:     cronStore,
		Model:    model,
		Toolsets: map[string]Toolset{"ext": slowTS},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	<-toolStarted
	if _, err := eng.cron.schedule(ctx, CronScheduleInput{
		ID:     "urgent-1",
		FireAt: time.Now().UTC().Add(30 * time.Millisecond),
		Reason: "urgent-cron-fire",
	}); err != nil {
		t.Fatalf("schedule urgent cron: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		return sawReceipt.Load() && sawCronUrgent.Load()
	}, "expected cron firing during foreground tool to trigger urgent thinking and hand off tool")

	close(releaseTool)
	waitUntil(t, 2*time.Second, func() bool {
		all, _ := st.ListTodos(context.Background(), "")
		for _, it := range all {
			if it.Source == jobSource && strings.Contains(it.Detail, "slow-bg-ok") {
				return true
			}
		}
		return false
	}, "expected handed-off tool to complete in background")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}
}
