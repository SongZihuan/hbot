package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTimeoutPolicyValidationAndRegistrationErrors(t *testing.T) {
	cases := []struct {
		name   string
		policy ToolTimeoutPolicy
	}{
		{"both zero", ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: 0, DefaultBackground: 0, MaxBackground: 0}},
		{"fg negative one", ToolTimeoutPolicy{DefaultForeground: -1, MaxForeground: time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"max fg negative", ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: -time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"bg negative two", ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: -2, MaxBackground: -1}},
		{"max bg negative two", ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: time.Second, MaxBackground: -2}},
		{"fg exceeds max", ToolTimeoutPolicy{DefaultForeground: 2 * time.Second, MaxForeground: time.Second, DefaultBackground: 0, MaxBackground: 0}},
		{"bg exceeds max", ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: 2 * time.Second, MaxBackground: time.Second}},
		{"bg unlimited exceeds finite max", ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: BackgroundTimeoutUnlimited, MaxBackground: time.Minute}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemStore()
			p := tc.policy
			_, err := New(Deps{
				Config:   Config{BotID: "b-invalid"},
				Timeline: st,
				Todo:     st,
				Model:    funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) { return &ThinkResponse{}, nil }},
				Toolsets: map[string]Toolset{"bad": funcToolset{
					specs: []ToolSpec{{Name: "bad__op", Timeout: &p}},
					fn:    func(_ context.Context, c ToolCall) (ToolResult, error) { return ToolResult{ToolCallID: c.ID}, nil },
				}},
			})
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
		})
	}

	// MaxBackgroundJobs < 0 也在 New 时拒绝。
	st := newMemStore()
	if _, err := New(Deps{
		Config:   Config{BotID: "b-neg-max", MaxBackgroundJobs: -1},
		Timeline: st,
		Todo:     st,
		Model:    funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) { return &ThinkResponse{}, nil }},
	}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for negative MaxBackgroundJobs, got %v", err)
	}
}

func TestForegroundCompletionAndTimeoutOverrides(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, 4, time.Second, nil)

	policy := ToolTimeoutPolicy{
		DefaultForeground: 200 * time.Millisecond,
		MaxForeground:     500 * time.Millisecond,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}

	var gotArgs string
	ts := funcToolset{
		specs: []ToolSpec{{Name: "op__echo", Timeout: &policy}},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			gotArgs = string(c.Arguments)
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "fast-ok"}, nil
		},
	}

	// 模型在上限内覆盖超时，且控制参数必须被剥离。
	res := jm.execute(ctx, ToolCall{
		ID:        "c1",
		Name:      "op__echo",
		Arguments: json.RawMessage(`{"msg":"hi","foreground_timeout":"300ms","background_timeout":3}`),
	}, ts, policy)
	if res.IsError || res.ToolCallID != "c1" || res.Content != "fast-ok" {
		t.Fatalf("unexpected foreground result: %+v", res)
	}
	if strings.Contains(gotArgs, "foreground_timeout") || strings.Contains(gotArgs, "background_timeout") || !strings.Contains(gotArgs, `"msg":"hi"`) {
		t.Fatalf("expected timeout control fields stripped, got %s", gotArgs)
	}
	if jobs, _ := js.ListJobs(ctx, ""); len(jobs) != 0 {
		t.Fatalf("expected no background job created for foreground completion, got %+v", jobs)
	}

	// 超出上限或不允许的覆盖均应报错。
	badArgs := []string{
		`{"foreground_timeout":"600ms"}`,
		`{"foreground_timeout":"-1"}`,
		`{"background_timeout":"10s"}`,
		`{"background_timeout":"-1"}`,
		`{"background_timeout":"-2s"}`,
		`{"foreground_timeout":"0","background_timeout":"0"}`,
		`{"foreground_timeout":"invalid"}`,
	}
	for _, raw := range badArgs {
		r := jm.execute(ctx, ToolCall{ID: "bad", Name: "op__echo", Arguments: json.RawMessage(raw)}, ts, policy)
		if !r.IsError || r.ToolCallID != "bad" {
			t.Fatalf("expected error for args %s, got %+v", raw, r)
		}
	}

	// 内置仅前台工具不允许设置后台超时。
	fgOnly := *foregroundOnlyPolicy(200 * time.Millisecond)
	r := jm.execute(ctx, ToolCall{ID: "fg", Name: ToolTodoList, Arguments: json.RawMessage(`{"background_timeout":"5s"}`)}, ts, fgOnly)
	if !r.IsError {
		t.Fatalf("expected background override rejected on foreground-only tool, got %+v", r)
	}
}

func TestForegroundTimeoutHandoffContinuesAndWakesLoop(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "start slow"})

	workerFinished := make(chan struct{})
	var step atomic.Int32
	var receipt string
	var wokeWithResult atomic.Bool

	slowPolicy := ToolTimeoutPolicy{
		DefaultForeground: 40 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	slowTS := funcToolset{
		specs: []ToolSpec{{Name: "slow__run", Timeout: &slowPolicy}},
		fn: func(ctx context.Context, c ToolCall) (ToolResult, error) {
			select {
			case <-time.After(150 * time.Millisecond):
				close(workerFinished)
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "bg-done-payload"}, nil
			case <-ctx.Done():
				return ToolResult{}, ctx.Err()
			}
		},
	}

	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		switch step.Add(1) {
		case 1:
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "slow-1", Name: "slow__run"},
				{ID: "done-1", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
			}}, nil
		default:
			for _, m := range req.Messages {
				if m.Role == RoleUser && strings.Contains(m.Content, "bg-done-payload") {
					wokeWithResult.Store(true)
					pending, _ := st.ListTodos(context.Background(), TodoPending)
					var tcs []ToolCall
					for i, item := range pending {
						tcs = append(tcs, ToolCall{
							ID:        fmt.Sprintf("ack-%d", i),
							Name:      ToolTodoComplete,
							Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
						})
					}
					return &ThinkResponse{ToolCalls: tcs}, nil
				}
			}
			return &ThinkResponse{Content: "waiting"}, nil
		}
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-handoff", RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Toolsets: map[string]Toolset{"slow": slowTS},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool { return wokeWithResult.Load() }, "expected loop woken by background completion")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	select {
	case <-workerFinished:
	default:
		t.Fatal("expected background worker to run to completion without being cancelled on handoff")
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "slow-1" {
			receipt = m.ToolResult.Content
		}
	}
	if !strings.Contains(receipt, `"job_id":"J1"`) || !strings.Contains(receipt, `"status":"running"`) || !strings.Contains(receipt, "待办队列") {
		t.Fatalf("expected background running receipt with job_id, got %q", receipt)
	}
}

func TestForegroundZeroStartsDirectlyInBackground(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	woke := make(chan struct{}, 1)
	jm := newJobManager(js, 2, time.Second, nil)
	jm.setWakeCallback(func() {
		select {
		case woke <- struct{}{}:
		default:
		}
	})

	policy := ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	started := make(chan struct{})
	release := make(chan struct{})
	ts := funcToolset{
		specs: []ToolSpec{{Name: "bg__imm", Timeout: &policy}},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			close(started)
			<-release
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "imm-ok"}, nil
		},
	}

	res := jm.execute(ctx, ToolCall{ID: "imm-1", Name: "bg__imm"}, ts, policy)
	if res.IsError || !strings.Contains(res.Content, `"status":"running"`) || !strings.Contains(res.Content, `"job_id":"J1"`) {
		t.Fatalf("expected immediate running receipt, got %+v", res)
	}
	<-started
	close(release)
	select {
	case <-woke:
	case <-time.After(2 * time.Second):
		t.Fatal("expected wake callback on background completion")
	}
	job, err := js.GetJob(ctx, "J1")
	if err != nil || job.Status != JobCompleted || job.Result != "imm-ok" {
		t.Fatalf("unexpected job state: %+v err=%v", job, err)
	}
}

func TestBackgroundZeroCancelsOnForegroundTimeout(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	jm := newJobManager(newMemJobStore(st), 2, time.Second, nil)

	policy := ToolTimeoutPolicy{
		DefaultForeground: 40 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
	var cancelled atomic.Bool
	ts := funcToolset{
		specs: []ToolSpec{{Name: "fg__only", Timeout: &policy}},
		fn: func(callCtx context.Context, _ ToolCall) (ToolResult, error) {
			<-callCtx.Done()
			cancelled.Store(true)
			return ToolResult{}, callCtx.Err()
		},
	}

	res := jm.execute(ctx, ToolCall{ID: "fg-1", Name: "fg__only"}, ts, policy)
	if !res.IsError || res.ToolCallID != "fg-1" || !strings.Contains(res.Content, "副作用不确定") {
		t.Fatalf("expected foreground timeout error with uncertain side effects, got %+v", res)
	}
	waitUntil(t, time.Second, cancelled.Load, "expected tool context cancelled on foreground timeout when bg=0")
}

func TestBackgroundTimeoutStartsFromHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, 4, time.Second, nil)

	// fg=80ms, bg=100ms：
	// - 耗时 120ms 的任务在转后台后只运行了 40ms（<100ms），必须成功完成。
	// - 耗时 400ms 的任务在转后台后超过 100ms，必须被取消并注明副作用不确定。
	policy := ToolTimeoutPolicy{
		DefaultForeground: 80 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: 100 * time.Millisecond,
		MaxBackground:     time.Second,
	}
	okTS := funcToolset{
		specs: []ToolSpec{{Name: "t__ok", Timeout: &policy}},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			select {
			case <-time.After(120 * time.Millisecond):
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "survived-handoff"}, nil
			case <-callCtx.Done():
				return ToolResult{}, callCtx.Err()
			}
		},
	}
	res1 := jm.execute(ctx, ToolCall{ID: "h1", Name: "t__ok"}, okTS, policy)
	if res1.IsError || !strings.Contains(res1.Content, `"job_id":"J1"`) {
		t.Fatalf("expected handoff receipt for J1, got %+v", res1)
	}
	waitUntil(t, 2*time.Second, func() bool {
		j, _ := js.GetJob(ctx, "J1")
		return j.Status != JobRunning
	}, "expected J1 finished")
	j1, _ := js.GetJob(ctx, "J1")
	if j1.Status != JobCompleted || j1.Result != "survived-handoff" {
		t.Fatalf("expected J1 completed since bg timeout starts at handoff, got %+v", j1)
	}

	timeoutTS := funcToolset{
		specs: []ToolSpec{{Name: "t__slow", Timeout: &policy}},
		fn: func(callCtx context.Context, _ ToolCall) (ToolResult, error) {
			<-callCtx.Done()
			return ToolResult{}, callCtx.Err()
		},
	}
	res2 := jm.execute(ctx, ToolCall{ID: "h2", Name: "t__slow"}, timeoutTS, policy)
	if res2.IsError || !strings.Contains(res2.Content, `"job_id":"J2"`) {
		t.Fatalf("expected handoff receipt for J2, got %+v", res2)
	}
	waitUntil(t, 2*time.Second, func() bool {
		j, _ := js.GetJob(ctx, "J2")
		return j.Status != JobRunning
	}, "expected J2 timed out")
	j2, _ := js.GetJob(ctx, "J2")
	if j2.Status != JobTimedOut || !strings.Contains(j2.Result, "副作用不确定") {
		t.Fatalf("expected J2 timed_out with uncertain side effects, got %+v", j2)
	}
}

func TestBackgroundUnlimitedCanBeInspectedAndCancelledWithoutDuplicate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, 2, time.Second, nil)

	policy := ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: BackgroundTimeoutUnlimited,
		MaxBackground:     BackgroundTimeoutUnlimited,
	}
	workerExited := make(chan struct{})
	ts := funcToolset{
		specs: []ToolSpec{{Name: "forever__run", Timeout: &policy}},
		fn: func(callCtx context.Context, _ ToolCall) (ToolResult, error) {
			<-callCtx.Done()
			time.Sleep(30 * time.Millisecond)
			close(workerExited)
			return ToolResult{Content: "late-exit"}, nil
		},
	}
	res := jm.execute(ctx, ToolCall{ID: "u1", Name: "forever__run"}, ts, policy)
	if res.IsError || !strings.Contains(res.Content, `"job_id":"J1"`) {
		t.Fatalf("expected running receipt, got %+v", res)
	}
	time.Sleep(80 * time.Millisecond)

	// 查询仍应处于 running 状态（不超时）。
	stRes, err := jm.Call(ctx, ToolCall{ID: "qs", Name: ToolJobStatus, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || stRes.IsError || !strings.Contains(stRes.Content, `"status":"running"`) {
		t.Fatalf("expected job running, got %+v err=%v", stRes, err)
	}

	// 模型主动取消。
	cancelRes, err := jm.Call(ctx, ToolCall{ID: "qc", Name: ToolJobCancel, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || cancelRes.IsError || !strings.Contains(cancelRes.Content, `"status":"cancelled"`) || !strings.Contains(cancelRes.Content, "副作用不确定") {
		t.Fatalf("expected cancelled result with uncertain side effects, got %+v err=%v", cancelRes, err)
	}
	<-workerExited
	time.Sleep(30 * time.Millisecond)

	// 取消后工作协程退出不得覆盖终态，也不得产生额外待办。
	j, _ := js.GetJob(ctx, "J1")
	if j.Status != JobCancelled {
		t.Fatalf("expected job remain cancelled, got %+v", j)
	}
	pending, _ := st.ListTodos(ctx, TodoPending)
	if len(pending) != 0 {
		t.Fatalf("expected no duplicate todo emitted after cancel, got %+v", pending)
	}
}

func TestBackgroundConcurrencyLimitAndRaceFreeSlotAccounting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, 2, time.Second, nil)

	release := make(chan struct{})
	immPolicy := ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{{Name: "slot__run", Timeout: &immPolicy}},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			select {
			case <-release:
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "slot-ok"}, nil
			case <-callCtx.Done():
				return ToolResult{}, callCtx.Err()
			}
		},
	}

	// 并发发起 6 个 fg=0 调用，恰好 2 个成功入后台，其余 4 个被拒绝。
	var wg sync.WaitGroup
	var okCount, errCount atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := jm.execute(ctx, ToolCall{ID: fmt.Sprintf("imm-%d", idx), Name: "slot__run"}, ts, immPolicy)
			if r.IsError {
				errCount.Add(1)
			} else {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if okCount.Load() != 2 || errCount.Load() != 4 {
		t.Fatalf("expected 2 admitted and 4 rejected, got ok=%d err=%d", okCount.Load(), errCount.Load())
	}

	// fg>0 超时转后台时已达上限，必须取消并注明副作用不确定。
	handoffPolicy := ToolTimeoutPolicy{
		DefaultForeground: 30 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	rOver := jm.execute(ctx, ToolCall{ID: "over-1", Name: "slot__run"}, ts, handoffPolicy)
	if !rOver.IsError || !strings.Contains(rOver.Content, "上限") || !strings.Contains(rOver.Content, "副作用不确定") {
		t.Fatalf("expected concurrency limit cancellation with uncertain side effects, got %+v", rOver)
	}

	close(release)
	waitUntil(t, 2*time.Second, func() bool {
		jobs, _ := js.ListJobs(ctx, JobRunning)
		return len(jobs) == 0
	}, "expected active jobs drained")
	// 释放名额后可以再次提交。
	rAfter := jm.execute(ctx, ToolCall{ID: "after-1", Name: "slot__run"}, ts, immPolicy)
	if rAfter.IsError || !strings.Contains(rAfter.Content, `"status":"running"`) {
		t.Fatalf("expected slot available after completion, got %+v", rAfter)
	}
}

func TestForegroundCompletionHandoffRaceExactlyOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, 200, time.Second, nil)

	policy := ToolTimeoutPolicy{
		DefaultForeground: 2 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{{Name: "race__op", Timeout: &policy}},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			time.Sleep(2 * time.Millisecond)
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "race-ok"}, nil
		},
	}

	const n = 40
	var fgDone, bgDone int
	for i := 0; i < n; i++ {
		res := jm.execute(ctx, ToolCall{ID: fmt.Sprintf("r-%d", i), Name: "race__op"}, ts, policy)
		if res.ToolCallID != fmt.Sprintf("r-%d", i) {
			t.Fatalf("mismatched tool_call_id: %+v", res)
		}
		if res.Content == "race-ok" {
			fgDone++
		} else if strings.Contains(res.Content, `"status":"running"`) {
			bgDone++
		} else {
			t.Fatalf("unexpected result: %+v", res)
		}
	}
	waitUntil(t, 3*time.Second, func() bool {
		jobs, _ := js.ListJobs(ctx, JobRunning)
		return len(jobs) == 0
	}, "expected all race background jobs completed")

	pending, _ := st.ListTodos(ctx, TodoPending)
	if len(pending) != bgDone {
		t.Fatalf("expected exactly %d background todos, got %d (fg=%d bg=%d)", bgDone, len(pending), fgDone, bgDone)
	}
}

func TestStepSerialExecutionAfterBackgroundHandoffAndPairing(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "serial handoff"})

	var mu sync.Mutex
	var events []string
	releaseBG := make(chan struct{})
	policy := ToolTimeoutPolicy{
		DefaultForeground: 30 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{
			{Name: "op__bg", Timeout: &policy},
			{Name: "op__next", Timeout: foregroundOnlyPolicy(time.Second)},
		},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			if c.Name == "op__bg" {
				mu.Lock()
				events = append(events, "bg-start")
				mu.Unlock()
				<-releaseBG
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "bg-finished"}, nil
			}
			mu.Lock()
			events = append(events, "next-start")
			mu.Unlock()
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "next-ok"}, nil
		},
	}

	var calls atomic.Int32
	model := funcModel{fn: func(_ context.Context, _ ThinkRequest) (*ThinkResponse, error) {
		if calls.Add(1) == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "c1", Name: "op__bg"},
				{ID: "c2", Name: "op__next"},
				{ID: "c3", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)},
			}}, nil
		}
		return &ThinkResponse{Content: "idle"}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-serial-bg"},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Toolsets: map[string]Toolset{"op": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	waitUntil(t, 2*time.Second, func() bool {
		g, _ := st.GetTodo(context.Background(), "T1")
		return g.Status == TodoDone
	}, "expected T1 completed")
	close(releaseBG)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	mu.Lock()
	gotEvents := strings.Join(events, ",")
	mu.Unlock()
	if gotEvents != "bg-start,next-start" {
		t.Fatalf("expected op__next to run only after op__bg handed off, got %s", gotEvents)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var ids []string
	for _, m := range st.msgs {
		if m.ToolResult != nil {
			ids = append(ids, m.ToolResult.ToolCallID)
		}
	}
	if strings.Join(ids, ",") != "c1,c2,c3" {
		t.Fatalf("expected paired tool results c1,c2,c3, got %v", ids)
	}
}

func TestRestartRecoversInterruptedJobOnce(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	js := newMemJobStore(st)
	if _, err := js.CreateJob(ctx, JobCreateInput{
		ToolCallID:        "old-1",
		ToolName:          "slow__task",
		ForegroundTimeout: time.Second,
		BackgroundTimeout: time.Minute,
	}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	var sawInterrupted atomic.Bool
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "interrupted") && strings.Contains(m.Content, "副作用不确定") {
				sawInterrupted.Store(true)
				pending, _ := st.ListTodos(ctx, TodoPending)
				var tcs []ToolCall
				for i, it := range pending {
					tcs = append(tcs, ToolCall{
						ID:        fmt.Sprintf("d-%d", i),
						Name:      ToolTodoComplete,
						Arguments: json.RawMessage(`{"id":"` + it.ID + `"}`),
					})
				}
				return &ThinkResponse{ToolCalls: tcs}, nil
			}
		}
		return &ThinkResponse{Content: "none"}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-restart"},
		Timeline: st,
		Todo:     st,
		Jobs:     js,
		Model:    model,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	runCtx1, cancel1 := context.WithCancel(ctx)
	done1 := make(chan error, 1)
	go func() { done1 <- eng.Run(runCtx1) }()
	waitUntil(t, 2*time.Second, func() bool { return sawInterrupted.Load() }, "expected interrupted job todo processed")
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("Run 1: %v", err)
	}

	// 再次重启不得重复产生中断事件。
	runCtx2, cancel2 := context.WithCancel(ctx)
	done2 := make(chan error, 1)
	go func() { done2 <- eng.Run(runCtx2) }()
	time.Sleep(80 * time.Millisecond)
	cancel2()
	if err := <-done2; err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	allTodos, _ := st.ListTodos(ctx, "")
	if len(allTodos) != 1 {
		t.Fatalf("expected exactly 1 interrupted todo across restarts, got %+v", allTodos)
	}
}
