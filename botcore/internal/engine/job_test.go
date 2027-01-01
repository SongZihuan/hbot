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

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/todo"
)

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
			_, err := New(Deps{
				Config:   Config{BotID: "b-invalid"},
				Timeline: st,
				Todo:     st,
				Model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
				Toolsets: map[string]Toolset{"bad": funcToolset{
					specs: []llmcontract.ToolSpec{{Name: "bad__op", Timeout: &p}},
					fn:    func(_ context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) { return llmcontract.ToolResult{ToolCallID: c.ID}, nil },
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
		Model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
	}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for negative MaxBackgroundJobs, got %v", err)
	}
}

func TestForegroundCompletionAndTimeoutOverrides(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, jobOptions{maxJobs: 4})

	policy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 200 * time.Millisecond,
		MaxForeground:     500 * time.Millisecond,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}

	var gotArgs string
	ts := funcToolset{
		specs: []llmcontract.ToolSpec{{Name: "op__echo", Timeout: &policy}},
		fn: func(_ context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			gotArgs = string(c.Arguments)
			return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "fast-ok"}, nil
		},
	}

	// 模型在上限内覆盖超时，且控制参数必须被剥离。
	res := jm.executeTool(ctx, toolExecInput{
		call: llmcontract.ToolCall{
			ID:        "c1",
			Name:      "op__echo",
			Arguments: json.RawMessage(`{"msg":"hi","foreground_timeout":"300ms","background_timeout":3}`),
		},
		spec:   ts.specs[0],
		invoke: ts.Call,
		policy: policy,
	}).result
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
		r := jm.executeTool(ctx, toolExecInput{
			call:   llmcontract.ToolCall{ID: "bad", Name: "op__echo", Arguments: json.RawMessage(raw)},
			spec:   ts.specs[0],
			invoke: ts.Call,
			policy: policy,
		}).result
		if !r.IsError || r.ToolCallID != "bad" {
			t.Fatalf("expected error for args %s, got %+v", raw, r)
		}
	}

	// 内置仅前台工具不允许设置后台超时。
	fgOnly := *foregroundOnlyPolicy(200 * time.Millisecond)
	r := jm.executeTool(ctx, toolExecInput{
		call:   llmcontract.ToolCall{ID: "fg", Name: todo.ToolList, Arguments: json.RawMessage(`{"background_timeout":"5s"}`)},
		invoke: ts.Call,
		policy: fgOnly,
	}).result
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
			st := newMemStore()
			js := newMemJobStore(st)
			jm := newJobManager(js, jobOptions{maxJobs: 4})

			var cancelled atomic.Bool
			p := tc.policy
			ts := funcToolset{
				specs: []llmcontract.ToolSpec{{Name: tc.toolName, Timeout: &p}},
				fn: func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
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
				},
			}

			res := jm.executeTool(ctx, toolExecInput{
				call:   llmcontract.ToolCall{ID: tc.callID, Name: tc.toolName},
				spec:   ts.specs[0],
				invoke: ts.Call,
				policy: p,
			}).result
			if tc.expectFGError {
				if !res.IsError || res.ToolCallID != tc.callID || !strings.Contains(res.Content, tc.expectResultText) {
					t.Fatalf("expected foreground timeout error with uncertain side effects, got %+v", res)
				}
				waitUntil(t, time.Second, cancelled.Load, "expected tool context cancelled on foreground timeout when bg=0")
				return
			}

			if res.IsError || !strings.Contains(res.Content, `"job_id":"J1"`) {
				t.Fatalf("expected handoff receipt for J1, got %+v", res)
			}
			waitUntil(t, 2*time.Second, func() bool {
				j, _ := js.GetJob(ctx, "J1")
				return j.Status != storecontract.JobRunning
			}, "expected J1 finished")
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
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, jobOptions{maxJobs: 2})

	policy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: llmcontract.BackgroundTimeoutUnlimited,
		MaxBackground:     llmcontract.BackgroundTimeoutUnlimited,
	}
	workerExited := make(chan struct{})
	ts := funcToolset{
		specs: []llmcontract.ToolSpec{{Name: "forever__run", Timeout: &policy}},
		fn: func(callCtx context.Context, _ llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			<-callCtx.Done()
			time.Sleep(30 * time.Millisecond)
			close(workerExited)
			return llmcontract.ToolResult{Content: "late-exit"}, nil
		},
	}
	res := jm.executeTool(ctx, toolExecInput{
		call:   llmcontract.ToolCall{ID: "u1", Name: "forever__run"},
		spec:   ts.specs[0],
		invoke: ts.Call,
		policy: policy,
	}).result
	if res.IsError || !strings.Contains(res.Content, `"job_id":"J1"`) {
		t.Fatalf("expected running receipt, got %+v", res)
	}
	time.Sleep(80 * time.Millisecond)

	// 查询仍应处于 running 状态（不超时）。
	stRes, err := jm.Call(ctx, llmcontract.ToolCall{ID: "qs", Name: ToolJobStatus, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || stRes.IsError || !strings.Contains(stRes.Content, `"status":"running"`) {
		t.Fatalf("expected job running, got %+v err=%v", stRes, err)
	}

	// 模型主动取消。
	cancelRes, err := jm.Call(ctx, llmcontract.ToolCall{ID: "qc", Name: ToolJobCancel, Arguments: json.RawMessage(`{"job_id":"J1"}`)})
	if err != nil || cancelRes.IsError || !strings.Contains(cancelRes.Content, `"status":"cancelled"`) || !strings.Contains(cancelRes.Content, "副作用不确定") {
		t.Fatalf("expected cancelled result with uncertain side effects, got %+v err=%v", cancelRes, err)
	}
	<-workerExited
	time.Sleep(30 * time.Millisecond)

	// 取消后工作协程退出不得覆盖终态，也不得产生额外待办。
	j, _ := js.GetJob(ctx, "J1")
	if j.Status != storecontract.JobCancelled {
		t.Fatalf("expected job remain cancelled, got %+v", j)
	}
	pending, _ := st.ListTodos(ctx, storecontract.TodoPending)
	if len(pending) != 0 {
		t.Fatalf("expected no duplicate todo emitted after cancel, got %+v", pending)
	}
}

func TestBackgroundConcurrencyLimitAndRaceFreeSlotAccounting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := newMemStore()
	js := newMemJobStore(st)
	jm := newJobManager(js, jobOptions{maxJobs: 2})

	release := make(chan struct{})
	immPolicy := llmcontract.ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []llmcontract.ToolSpec{{Name: "slot__run", Timeout: &immPolicy}},
		fn: func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			select {
			case <-release:
				return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "slot-ok"}, nil
			case <-callCtx.Done():
				return llmcontract.ToolResult{}, callCtx.Err()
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
			r := jm.executeTool(ctx, toolExecInput{
				call:   llmcontract.ToolCall{ID: fmt.Sprintf("imm-%d", idx), Name: "slot__run"},
				spec:   ts.specs[0],
				invoke: ts.Call,
				policy: immPolicy,
			}).result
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
	rOver := jm.executeTool(ctx, toolExecInput{
		call:   llmcontract.ToolCall{ID: "over-1", Name: "slot__run"},
		spec:   ts.specs[0],
		invoke: ts.Call,
		policy: handoffPolicy,
	}).result
	if !rOver.IsError || !strings.Contains(rOver.Content, "上限") || !strings.Contains(rOver.Content, "副作用不确定") {
		t.Fatalf("expected concurrency limit cancellation with uncertain side effects, got %+v", rOver)
	}

	close(release)
	waitUntil(t, 2*time.Second, func() bool {
		jobs, _ := js.ListJobs(ctx, storecontract.JobRunning)
		return len(jobs) == 0
	}, "expected active jobs drained")
	// 释放名额后可以再次提交。
	rAfter := jm.executeTool(ctx, toolExecInput{
		call:   llmcontract.ToolCall{ID: "after-1", Name: "slot__run"},
		spec:   ts.specs[0],
		invoke: ts.Call,
		policy: immPolicy,
	}).result
	if rAfter.IsError || !strings.Contains(rAfter.Content, `"status":"running"`) {
		t.Fatalf("expected slot available after completion, got %+v", rAfter)
	}
}
