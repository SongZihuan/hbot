package job_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/job"
)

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

type stubTodoStore struct {
	storecontract.TodoStore
	mu   sync.Mutex
	seen map[string]bool
}

func (s *stubTodoStore) EnqueueObservation(_ context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	key := obs.EndpointID + "\x00" + obs.EventID
	if s.seen[key] {
		return storecontract.TodoItem{}, false, nil
	}
	s.seen[key] = true
	return storecontract.TodoItem{ID: "T1", Source: obs.EndpointID, EventID: obs.EventID, Title: obs.Text}, true, nil
}

func TestForegroundCompletionAndTimeoutOverrides(t *testing.T) {
	ctx := context.Background()
	js := job.NewMemStore(nil)
	jm := job.New(js, job.Options{MaxJobs: 4})

	policy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 200 * time.Millisecond,
		MaxForeground:     500 * time.Millisecond,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}

	var gotArgs string
	spec := llmcontract.ToolSpec{Name: "op__echo", Timeout: &policy}
	invoke := func(_ context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
		gotArgs = string(c.Arguments)
		return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "fast-ok"}, nil
	}

	// 模型在上限内覆盖超时，且控制参数必须被剥离。
	res := jm.Execute(ctx, job.ExecInput{
		Call: llmcontract.ToolCall{
			ID:        "c1",
			Name:      "op__echo",
			Arguments: json.RawMessage(`{"msg":"hi","foreground_timeout":"300ms","background_timeout":3}`),
		},
		Spec:   spec,
		Invoke: invoke,
		Policy: policy,
	}).Result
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
		r := jm.Execute(ctx, job.ExecInput{
			Call:   llmcontract.ToolCall{ID: "bad", Name: "op__echo", Arguments: json.RawMessage(raw)},
			Spec:   spec,
			Invoke: invoke,
			Policy: policy,
		}).Result
		if !r.IsError || r.ToolCallID != "bad" {
			t.Fatalf("expected error for args %s, got %+v", raw, r)
		}
	}

	// 内置仅前台工具不允许设置后台超时。
	fgOnly := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 200 * time.Millisecond,
		MaxForeground:     200 * time.Millisecond,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
	r := jm.Execute(ctx, job.ExecInput{
		Call:   llmcontract.ToolCall{ID: "fg", Name: "todo__list", Arguments: json.RawMessage(`{"background_timeout":"5s"}`)},
		Invoke: invoke,
		Policy: fgOnly,
	}).Result
	if !r.IsError {
		t.Fatalf("expected background override rejected on foreground-only tool, got %+v", r)
	}
}

func TestBackgroundTimeoutStartsFromHandoff(t *testing.T) {
	cases := []struct {
		name             string
		toolName         string
		callID           string
		policy           llmcontract.ToolTimeoutPolicy
		workDuration     time.Duration
		expectFGError    bool
		expectJobStatus  storecontract.JobStatus
		expectResultText string
	}{
		{
			name:     "completes_after_handoff",
			toolName: "t__ok",
			callID:   "h1",
			policy: llmcontract.ToolTimeoutPolicy{
				DefaultForeground: 80 * time.Millisecond,
				MaxForeground:     time.Second,
				DefaultBackground: 100 * time.Millisecond,
				MaxBackground:     time.Second,
			},
			workDuration:     120 * time.Millisecond,
			expectJobStatus:  storecontract.JobCompleted,
			expectResultText: "survived-handoff",
		},
		{
			name:     "times_out_in_background",
			toolName: "t__slow",
			callID:   "h2",
			policy: llmcontract.ToolTimeoutPolicy{
				DefaultForeground: 80 * time.Millisecond,
				MaxForeground:     time.Second,
				DefaultBackground: 100 * time.Millisecond,
				MaxBackground:     time.Second,
			},
			expectJobStatus:  storecontract.JobTimedOut,
			expectResultText: "副作用不确定",
		},
		{
			name:     "bg_zero_cancels_on_fg_timeout",
			toolName: "fg__only",
			callID:   "fg-1",
			policy: llmcontract.ToolTimeoutPolicy{
				DefaultForeground: 40 * time.Millisecond,
				MaxForeground:     time.Second,
				DefaultBackground: 0,
				MaxBackground:     0,
			},
			expectFGError:    true,
			expectResultText: "副作用不确定",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			js := job.NewMemStore(&stubTodoStore{})
			var wakes atomic.Int32
			jm := job.New(js, job.Options{MaxJobs: 4, Wake: func() { wakes.Add(1) }})

			var cancelled atomic.Bool
			p := tc.policy
			spec := llmcontract.ToolSpec{Name: tc.toolName, Timeout: &p}
			invoke := func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
				if tc.workDuration > 0 {
					select {
					case <-time.After(tc.workDuration):
						return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: tc.expectResultText}, nil
					case <-callCtx.Done():
						cancelled.Store(true)
						return llmcontract.ToolResult{}, callCtx.Err()
					}
				}
				<-callCtx.Done()
				cancelled.Store(true)
				return llmcontract.ToolResult{}, callCtx.Err()
			}

			res := jm.Execute(ctx, job.ExecInput{
				Call:   llmcontract.ToolCall{ID: tc.callID, Name: tc.toolName},
				Spec:   spec,
				Invoke: invoke,
				Policy: p,
			}).Result
			if tc.expectFGError {
				if !res.IsError || res.ToolCallID != tc.callID || !strings.Contains(res.Content, tc.expectResultText) {
					t.Fatalf("expected foreground timeout error with uncertain side effects, got %+v", res)
				}
				waitUntil(t, time.Second, cancelled.Load, "expected tool context cancelled on foreground timeout when bg=0")
				if got := wakes.Load(); got != 0 {
					t.Fatalf("expected no wake callback on foreground-only timeout, got %d", got)
				}
				return
			}

			if res.IsError || !strings.Contains(res.Content, `"job_id":"J1"`) {
				t.Fatalf("expected handoff receipt for J1, got %+v", res)
			}
			waitUntil(t, 2*time.Second, func() bool {
				j, _ := js.GetJob(ctx, "J1")
				return j.Status != storecontract.JobRunning && wakes.Load() > 0
			}, "expected J1 finished and wake callback invoked")
			if got := wakes.Load(); got != 1 {
				t.Fatalf("expected wake callback called once, got %d", got)
			}
			j, _ := js.GetJob(ctx, "J1")
			if j.Status != tc.expectJobStatus || !strings.Contains(j.Result, tc.expectResultText) {
				t.Fatalf("unexpected job state: got %+v want status=%s result contains %q", j, tc.expectJobStatus, tc.expectResultText)
			}
		})
	}
}

func TestBackgroundUnlimitedCanBeInspectedAndCancelledWithoutDuplicate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	js := job.NewMemStore(nil)
	jm := job.New(js, job.Options{MaxJobs: 2})

	policy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: llmcontract.BackgroundTimeoutUnlimited,
		MaxBackground:     llmcontract.BackgroundTimeoutUnlimited,
	}
	workerExited := make(chan struct{})
	spec := llmcontract.ToolSpec{Name: "forever__run", Timeout: &policy}
	invoke := func(callCtx context.Context, _ llmcontract.ToolCall) (llmcontract.ToolResult, error) {
		<-callCtx.Done()
		time.Sleep(30 * time.Millisecond)
		close(workerExited)
		return llmcontract.ToolResult{Content: "late-exit"}, nil
	}
	res := jm.Execute(ctx, job.ExecInput{
		Call:   llmcontract.ToolCall{ID: "u1", Name: "forever__run"},
		Spec:   spec,
		Invoke: invoke,
		Policy: policy,
	}).Result
	if res.IsError || !strings.Contains(res.Content, `"job_id":"J1"`) {
		t.Fatalf("expected running receipt, got %+v", res)
	}
	time.Sleep(80 * time.Millisecond)

	// 查询仍应处于 running 状态（不超时）。
	stRes, err := jm.Call(ctx, llmcontract.ToolCall{ID: "qs", Name: job.ToolStatus, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || stRes.IsError || !strings.Contains(stRes.Content, `"status":"running"`) {
		t.Fatalf("expected job running, got %+v err=%v", stRes, err)
	}

	// 模型主动取消。
	cancelRes, err := jm.Call(ctx, llmcontract.ToolCall{ID: "qc", Name: job.ToolCancel, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || cancelRes.IsError || !strings.Contains(cancelRes.Content, `"status":"cancelled"`) || !strings.Contains(cancelRes.Content, "副作用不确定") {
		t.Fatalf("expected cancelled result with uncertain side effects, got %+v err=%v", cancelRes, err)
	}
	<-workerExited
	time.Sleep(30 * time.Millisecond)

	// 取消后工作协程退出不得覆盖终态。
	j, _ := js.GetJob(ctx, "J1")
	if j.Status != storecontract.JobCancelled {
		t.Fatalf("expected job remain cancelled, got %+v", j)
	}
}

func TestBackgroundConcurrencyLimitAndRaceFreeSlotAccounting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	js := job.NewMemStore(nil)
	jm := job.New(js, job.Options{MaxJobs: 2})

	release := make(chan struct{})
	immPolicy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	spec := llmcontract.ToolSpec{Name: "slot__run", Timeout: &immPolicy}
	invoke := func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
		select {
		case <-release:
			return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "slot-ok"}, nil
		case <-callCtx.Done():
			return llmcontract.ToolResult{}, callCtx.Err()
		}
	}

	// 并发发起 6 个 fg=0 调用，恰好 2 个成功入后台，其余 4 个被拒绝。
	var wg sync.WaitGroup
	var okCount, errCount atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := jm.Execute(ctx, job.ExecInput{
				Call:   llmcontract.ToolCall{ID: fmt.Sprintf("imm-%d", idx), Name: "slot__run"},
				Spec:   spec,
				Invoke: invoke,
				Policy: immPolicy,
			}).Result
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
	handoffPolicy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 30 * time.Millisecond,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	rOver := jm.Execute(ctx, job.ExecInput{
		Call:   llmcontract.ToolCall{ID: "over-1", Name: "slot__run"},
		Spec:   spec,
		Invoke: invoke,
		Policy: handoffPolicy,
	}).Result
	if !rOver.IsError || !strings.Contains(rOver.Content, "上限") || !strings.Contains(rOver.Content, "副作用不确定") {
		t.Fatalf("expected concurrency limit cancellation with uncertain side effects, got %+v", rOver)
	}

	close(release)
	waitUntil(t, 2*time.Second, func() bool {
		jobs, _ := js.ListJobs(ctx, storecontract.JobRunning)
		return len(jobs) == 0
	}, "expected active jobs drained")
	// 释放名额后可以再次提交。
	rAfter := jm.Execute(ctx, job.ExecInput{
		Call:   llmcontract.ToolCall{ID: "after-1", Name: "slot__run"},
		Spec:   spec,
		Invoke: invoke,
		Policy: immPolicy,
	}).Result
	if rAfter.IsError || !strings.Contains(rAfter.Content, `"status":"running"`) {
		t.Fatalf("expected slot available after completion, got %+v", rAfter)
	}
}

func TestRecoverInterruptedInvokesWakeCallbackOnce(t *testing.T) {
	ctx := context.Background()
	js := job.NewMemStore(&stubTodoStore{})
	if _, err := js.CreateJob(ctx, storecontract.JobCreateInput{
		ToolCallID: "rc1",
		ToolName:   "slow__op",
	}); err != nil {
		t.Fatalf("create running job: %v", err)
	}
	var wakes atomic.Int32
	jm := job.New(js, job.Options{MaxJobs: 2, Wake: func() { wakes.Add(1) }})

	if _, err := jm.RecoverInterrupted(ctx); err != nil {
		t.Fatalf("first recover: %v", err)
	}
	if got := wakes.Load(); got != 1 {
		t.Fatalf("expected wake callback called once after first recover, got %d", got)
	}
	if _, err := jm.RecoverInterrupted(ctx); err != nil {
		t.Fatalf("second recover: %v", err)
	}
	if got := wakes.Load(); got != 1 {
		t.Fatalf("expected wake callback remain once after second recover, got %d", got)
	}
}
