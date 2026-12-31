package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUrgentThinkHandsOffBackgroundCapableTool(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "start slow"})

	toolStarted := make(chan struct{})
	releaseTool := make(chan struct{})
	toolCancelled := atomic.Bool{}
	toolFinished := make(chan struct{})
	emitUrgent := make(chan Observation, 1)

	var receiptTime time.Time
	var mu sync.Mutex
	var sawUrgent, sawBGResult atomic.Bool

	// fg=5s 远大于测试耗时；bg=120ms 在转后台时刻起算。
	// 若转后台后等待 50ms 再完成（总共已超过 120ms 若从启动起算），说明 bg 超时确实从转入后台时刻起算。
	policy := ToolTimeoutPolicy{
		DefaultForeground: 5 * time.Second,
		MaxForeground:     10 * time.Second,
		DefaultBackground: 120 * time.Millisecond,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{{Name: "work__slow", Timeout: &policy}},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			close(toolStarted)
			select {
			case <-releaseTool:
				close(toolFinished)
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "urgent-bg-final"}, nil
			case <-callCtx.Done():
				toolCancelled.Store(true)
				return ToolResult{}, callCtx.Err()
			}
		},
	}

	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		select {
		case obs := <-emitUrgent:
			emit(ctx, obs)
		case <-ctx.Done():
		}
		<-ctx.Done()
		return nil
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "slow-1", Name: "work__slow"}}}, nil
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent event!") {
				mu.Lock()
				if receiptTime.IsZero() {
					receiptTime = time.Now()
				}
				mu.Unlock()
				sawUrgent.Store(true)
			}
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent-bg-final") {
				sawBGResult.Store(true)
			}
		}
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-urgent-bg", RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Sources:  map[string]EventSource{"ext": src},
		Toolsets: map[string]Toolset{"work": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	select {
	case <-toolStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("tool did not start")
	}

	// 等待超过 bg(120ms) 再触发突发转后台，验证后台超时从转入后台时刻起算。
	time.Sleep(150 * time.Millisecond)
	startUrgent := time.Now()
	emitUrgent <- Observation{EndpointID: "ext", EventID: "e-1", EventName: "msg", Text: "urgent event!"}

	waitUntil(t, 1500*time.Millisecond, sawUrgent.Load, "expected model to handle urgent event immediately")
	if elapsed := time.Since(startUrgent); elapsed > 1500*time.Millisecond {
		t.Fatalf("urgent handoff took too long: %s", elapsed)
	}
	if toolCancelled.Load() {
		t.Fatal("expected background-capable tool NOT to be cancelled on urgent handoff")
	}

	time.Sleep(30 * time.Millisecond)
	close(releaseTool)
	waitUntil(t, 2*time.Second, sawBGResult.Load, "expected background job result to wake loop after urgent handoff")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}
	select {
	case <-toolFinished:
	default:
		t.Fatal("expected background worker to finish")
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var receipt string
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "slow-1" {
			receipt = m.ToolResult.Content
		}
	}
	if !strings.Contains(receipt, `"job_id":"J1"`) || !strings.Contains(receipt, `"status":"running"`) {
		t.Fatalf("expected running receipt with job_id J1, got %q", receipt)
	}
}

func TestUrgentThinkCancelsForegroundOnlyUnresponsiveToolAndIgnoresLateReturn(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "start fg-only"})

	started := make(chan struct{})
	releaseStuck := make(chan struct{})
	lateReturned := make(chan struct{})
	cancelled := atomic.Bool{}
	emitUrgent := make(chan Observation, 1)

	var sawUrgent, followUpRan atomic.Bool
	fgOnly := foregroundOnlyPolicy(5 * time.Second)
	ts := funcToolset{
		specs: []ToolSpec{
			{Name: "fg__stuck", Timeout: fgOnly},
			{Name: "fg__next", Timeout: fgOnly},
		},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			if c.Name == "fg__stuck" {
				close(started)
				go func() {
					<-callCtx.Done()
					cancelled.Store(true)
				}()
				// 故意完全忽略 callCtx.Done()，模拟不响应取消信号的工具。
				<-releaseStuck
				defer close(lateReturned)
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "LATE_IGNORED_VALUE"}, nil
			}
			followUpRan.Store(true)
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "next-ok"}, nil
		},
	}

	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		select {
		case obs := <-emitUrgent:
			emit(ctx, obs)
		case <-ctx.Done():
		}
		<-ctx.Done()
		return nil
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "stuck-1", Name: "fg__stuck"}}}, nil
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent interrupt") {
				sawUrgent.Store(true)
			}
		}
		if sawUrgent.Load() && !followUpRan.Load() {
			tcs = append(tcs, ToolCall{ID: "after-1", Name: "fg__next"})
		}
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-urgent-fg", RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Sources:  map[string]EventSource{"ext": src},
		Toolsets: map[string]Toolset{"fg": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		close(releaseStuck)
		t.Fatal("stuck tool did not start")
	}

	emitUrgent <- Observation{EndpointID: "ext", EventID: "e-fg", EventName: "msg", Text: "urgent interrupt"}
	waitUntil(t, 1500*time.Millisecond, sawUrgent.Load, "expected unresponsive tool cancelled without blocking loop")
	waitUntil(t, 1500*time.Millisecond, cancelled.Load, "expected cancel signal delivered to stuck tool")
	waitUntil(t, 1500*time.Millisecond, followUpRan.Load, "expected follow-up tool to execute normally")

	// 释放旧协程，等待其迟到返回并确认不重复写入时间线。
	close(releaseStuck)
	select {
	case <-lateReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("stuck goroutine did not exit after release")
	}
	time.Sleep(50 * time.Millisecond)

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var stuckResults []ToolResult
	for _, m := range st.msgs {
		if m.ToolResult == nil {
			continue
		}
		if strings.Contains(m.ToolResult.Content, "LATE_IGNORED_VALUE") {
			t.Fatalf("late return leaked into timeline: %+v", m.ToolResult)
		}
		if m.ToolResult.ToolCallID == "stuck-1" {
			stuckResults = append(stuckResults, *m.ToolResult)
		}
	}
	if len(stuckResults) != 1 || !stuckResults[0].IsError || !strings.Contains(stuckResults[0].Content, "副作用不确定") {
		t.Fatalf("expected single uncertain-side-effect result for stuck-1, got %+v", stuckResults)
	}
}

func TestUrgentThinkTriggeredByBackgroundJobCompletion(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "launch bg then fg"})

	releaseBG := make(chan struct{})
	fgStarted := make(chan struct{})
	releaseFG := make(chan struct{})
	defer close(releaseFG)

	var sawBGNotice atomic.Bool
	bgPolicy := ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	fgPolicy := ToolTimeoutPolicy{
		DefaultForeground: 5 * time.Second,
		MaxForeground:     10 * time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{
			{Name: "op__bg", Timeout: &bgPolicy},
			{Name: "op__fg", Timeout: &fgPolicy},
		},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			if c.Name == "op__bg" {
				<-releaseBG
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "bg-trigger-done"}, nil
			}
			close(fgStarted)
			<-releaseFG
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "fg-late"}, nil
		},
	}

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "bg-1", Name: "op__bg"},
				{ID: "fg-1", Name: "op__fg"},
			}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "bg-trigger-done") {
				sawBGNotice.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-bg-triggers-urgent", RetryBackoff: 10 * time.Millisecond},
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

	select {
	case <-fgStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("op__fg did not start")
	}
	// 后台任务完成入队，应触发正在前台运行的 op__fg 立即转后台。
	close(releaseBG)
	waitUntil(t, 1500*time.Millisecond, sawBGNotice.Load, "expected background job completion to trigger urgent thinking")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var fgReceipt string
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "fg-1" {
			fgReceipt = m.ToolResult.Content
		}
	}
	if !strings.Contains(fgReceipt, `"job_id":"J2"`) || !strings.Contains(fgReceipt, `"status":"running"`) {
		t.Fatalf("expected op__fg handed off to J2 on urgent bg completion, got %q", fgReceipt)
	}
}

func TestUrgentThinkConcurrencyLimitCancelsWithoutBlocking(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "fill slot and run fg"})

	releaseBG := make(chan struct{})
	defer close(releaseBG)
	fgStarted := make(chan struct{})
	releaseFG := make(chan struct{})
	defer close(releaseFG)
	emitUrgent := make(chan Observation, 1)
	var sawUrgent atomic.Bool

	bgPolicy := ToolTimeoutPolicy{
		DefaultForeground: 0,
		MaxForeground:     time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	fgPolicy := ToolTimeoutPolicy{
		DefaultForeground: 5 * time.Second,
		MaxForeground:     10 * time.Second,
		DefaultBackground: 2 * time.Second,
		MaxBackground:     5 * time.Second,
	}
	ts := funcToolset{
		specs: []ToolSpec{
			{Name: "lim__bg", Timeout: &bgPolicy},
			{Name: "lim__fg", Timeout: &fgPolicy},
		},
		fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
			if c.Name == "lim__bg" {
				<-releaseBG
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "bg-held"}, nil
			}
			close(fgStarted)
			// 不响应取消，验证达到上限无法转后台时也不阻塞。
			<-releaseFG
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "fg-late"}, nil
		},
	}

	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		select {
		case obs := <-emitUrgent:
			emit(ctx, obs)
		case <-ctx.Done():
		}
		<-ctx.Done()
		return nil
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "bg-fill", Name: "lim__bg"},
				{ID: "fg-over", Name: "lim__fg"},
			}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent limit") {
				sawUrgent.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-urgent-limit", MaxBackgroundJobs: 1, RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Sources:  map[string]EventSource{"ext": src},
		Toolsets: map[string]Toolset{"lim": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	select {
	case <-fgStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("lim__fg did not start")
	}
	emitUrgent <- Observation{EndpointID: "ext", EventID: "e-lim", EventName: "msg", Text: "urgent limit"}
	waitUntil(t, 1500*time.Millisecond, sawUrgent.Load, "expected loop to handle urgent event despite full background limit")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var fgRes ToolResult
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "fg-over" {
			fgRes = *m.ToolResult
		}
	}
	if !fgRes.IsError || !strings.Contains(fgRes.Content, "上限") || !strings.Contains(fgRes.Content, "副作用不确定") {
		t.Fatalf("expected concurrency limit cancellation with uncertain side effects, got %+v", fgRes)
	}
}

func TestUrgentThinkPairsAllCallsAndSkipsRemainingInStep(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "multi calls"})

	started := make(chan struct{})
	emitUrgent := make(chan Observation, 1)
	var executedCalls []string
	var mu sync.Mutex
	var sawUrgent atomic.Bool

	fgOnly := foregroundOnlyPolicy(5 * time.Second)
	ts := funcToolset{
		specs: []ToolSpec{
			{Name: "m__one", Timeout: fgOnly},
			{Name: "m__two", Timeout: fgOnly},
			{Name: "m__three", Timeout: fgOnly},
		},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			mu.Lock()
			executedCalls = append(executedCalls, c.Name)
			mu.Unlock()
			if c.Name == "m__one" {
				close(started)
				<-callCtx.Done()
				return ToolResult{}, callCtx.Err()
			}
			return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "unexpected"}, nil
		},
	}

	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		select {
		case obs := <-emitUrgent:
			emit(ctx, obs)
		case <-ctx.Done():
		}
		<-ctx.Done()
		return nil
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{
				{ID: "c1", Name: "m__one"},
				{ID: "c2", Name: "m__two"},
				{ID: "c3", Name: "m__three"},
			}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "urgent skip") {
				sawUrgent.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-skip", RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Sources:  map[string]EventSource{"ext": src},
		Toolsets: map[string]Toolset{"m": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("m__one did not start")
	}
	emitUrgent <- Observation{EndpointID: "ext", EventID: "e-skip", EventName: "msg", Text: "urgent skip"}
	waitUntil(t, 1500*time.Millisecond, sawUrgent.Load, "expected urgent event handled immediately")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	mu.Lock()
	if strings.Join(executedCalls, ",") != "m__one" {
		mu.Unlock()
		t.Fatalf("expected only m__one executed, got %v", executedCalls)
	}
	mu.Unlock()

	st.mu.Lock()
	defer st.mu.Unlock()
	results := make(map[string]ToolResult)
	for _, m := range st.msgs {
		if m.ToolResult != nil {
			results[m.ToolResult.ToolCallID] = *m.ToolResult
		}
	}
	if !strings.Contains(results["c1"].Content, "副作用不确定") {
		t.Fatalf("expected c1 uncertain side effects, got %+v", results["c1"])
	}
	for _, id := range []string{"c2", "c3"} {
		r, ok := results[id]
		if !ok || !r.IsError || !strings.Contains(r.Content, "尚未执行") {
			t.Fatalf("expected paired skipped result for %s, got %+v", id, r)
		}
	}
}

func TestPreExistingTodosAndDuplicatesDoNotInterruptForegroundTool(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T1", Title: "pre-existing 1"})
	_, _ = st.CreateTodo(context.Background(), TodoCreateInput{ID: "T2", Title: "pre-existing 2"})
	_, _, _ = st.EnqueueObservation(context.Background(), Observation{EndpointID: "ext", EventID: "dup-1", EventName: "msg", Text: "already queued"})

	toolStarted := make(chan struct{})
	dupSent := make(chan struct{})
	emitDup := make(chan Observation, 1)
	emitIdle := make(chan Observation, 1)
	var toolDoneNormal, idleEventDone atomic.Bool

	fgOnly := foregroundOnlyPolicy(2 * time.Second)
	ts := funcToolset{
		specs: []ToolSpec{{Name: "ok__slow", Timeout: fgOnly}},
		fn: func(callCtx context.Context, c ToolCall) (ToolResult, error) {
			close(toolStarted)
			select {
			case <-time.After(120 * time.Millisecond):
				toolDoneNormal.Store(true)
				return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "normal-ok"}, nil
			case <-callCtx.Done():
				return ToolResult{}, callCtx.Err()
			}
		},
	}

	src := EventSourceFunc(func(ctx context.Context, emit ObservationSink) error {
		for {
			select {
			case obs := <-emitDup:
				emit(ctx, obs)
				close(dupSent)
			case obs := <-emitIdle:
				emit(ctx, obs)
			case <-ctx.Done():
				return nil
			}
		}
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req ThinkRequest) (*ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &ThinkResponse{ToolCalls: []ToolCall{{ID: "norm-1", Name: "ok__slow"}}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == RoleUser && strings.Contains(m.Content, "arrived while idle") {
				idleEventDone.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		var tcs []ToolCall
		for i, item := range pending {
			tcs = append(tcs, ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      ToolTodoComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := New(Deps{
		Config:   Config{BotID: "b-no-spurious", RetryBackoff: 10 * time.Millisecond},
		Timeline: st,
		Todo:     st,
		Model:    model,
		Sources:  map[string]EventSource{"ext": src},
		Toolsets: map[string]Toolset{"ok": ts},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.Run(ctx) }()

	select {
	case <-toolStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("ok__slow did not start")
	}
	// 发送重复事件（newly==false），不得打断前台工具。
	emitDup <- Observation{EndpointID: "ext", EventID: "dup-1", EventName: "msg", Text: "already queued"}
	<-dupSent
	waitUntil(t, 2*time.Second, toolDoneNormal.Load, "expected tool to finish normally without interruption")

	// 等待进入空闲后推送新事件，应照常在下一轮处理。
	waitUntil(t, 2*time.Second, func() bool {
		pending, _ := st.ListTodos(context.Background(), TodoPending)
		return len(pending) == 0
	}, "expected queue idle")
	emitIdle <- Observation{EndpointID: "ext", EventID: "idle-1", EventName: "msg", Text: "arrived while idle"}
	waitUntil(t, 2*time.Second, idleEventDone.Load, "expected idle event handled normally")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.Run: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var normRes ToolResult
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "norm-1" {
			normRes = *m.ToolResult
		}
	}
	if normRes.IsError || normRes.Content != "normal-ok" {
		t.Fatalf("expected normal-ok result, got %+v", normRes)
	}
}

func TestUrgentTimeoutCompletionThreeWayRace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 分别压测可转后台（bg>0）与不可转后台（bg==0）两条路径。
	cases := []struct {
		name   string
		policy ToolTimeoutPolicy
	}{
		{
			name: "background_capable",
			policy: ToolTimeoutPolicy{
				DefaultForeground: 2 * time.Millisecond,
				MaxForeground:     time.Second,
				DefaultBackground: time.Second,
				MaxBackground:     5 * time.Second,
			},
		},
		{
			name: "foreground_only",
			policy: ToolTimeoutPolicy{
				DefaultForeground: 2 * time.Millisecond,
				MaxForeground:     time.Second,
				DefaultBackground: 0,
				MaxBackground:     0,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemStore()
			js := newMemJobStore(st)
			jm := newJobManager(js, 200, time.Second, nil)
			p := tc.policy
			ts := funcToolset{
				specs: []ToolSpec{{Name: "race__op", Timeout: &p}},
				fn: func(_ context.Context, c ToolCall) (ToolResult, error) {
					time.Sleep(2 * time.Millisecond)
					return ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "race-ok"}, nil
				},
			}

			const n = 40
			var bgDone int
			for i := 0; i < n; i++ {
				urgentCh := make(chan struct{})
				go func() {
					time.Sleep(2 * time.Millisecond)
					close(urgentCh)
				}()
				id := fmt.Sprintf("%s-%d", tc.name, i)
				out := jm.executeTool(ctx, toolExecInput{
					call:     ToolCall{ID: id, Name: "race__op"},
					toolset:  ts,
					policy:   p,
					urgentCh: urgentCh,
				})
				if out.result.ToolCallID != id {
					t.Fatalf("mismatched tool_call_id: want %s got %+v", id, out.result)
				}
				switch {
				case out.result.Content == "race-ok":
				case strings.Contains(out.result.Content, `"status":"running"`):
					bgDone++
				case out.result.IsError && strings.Contains(out.result.Content, "副作用不确定"):
				default:
					t.Fatalf("unexpected outcome: %+v", out)
				}
			}
			waitUntil(t, 3*time.Second, func() bool {
				jobs, _ := js.ListJobs(ctx, JobRunning)
				return len(jobs) == 0
			}, "expected all race background jobs completed")
			pending, _ := st.ListTodos(ctx, TodoPending)
			if len(pending) != bgDone {
				t.Fatalf("expected %d background completion todos, got %d", bgDone, len(pending))
			}
		})
	}
}
