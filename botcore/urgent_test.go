package botcore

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
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/todo"
)

func TestUrgentThinkPairsAllCallsAndSkipsRemainingInStep(t *testing.T) {
	st := newMemStore()
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "multi calls"})

	started := make(chan struct{})
	emitUrgent := make(chan mcpcontract.Observation, 1)
	var executedCalls []string
	var mu sync.Mutex
	var sawUrgent atomic.Bool

	fgOnly := foregroundOnlyPolicy(5 * time.Second)
	ts := funcToolset{
		specs: []llmcontract.ToolSpec{
			{Name: "m__one", Timeout: fgOnly},
			{Name: "m__two", Timeout: fgOnly},
			{Name: "m__three", Timeout: fgOnly},
		},
		fn: func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			mu.Lock()
			executedCalls = append(executedCalls, c.Name)
			mu.Unlock()
			if c.Name == "m__one" {
				close(started)
				<-callCtx.Done()
				return llmcontract.ToolResult{}, callCtx.Err()
			}
			return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "unexpected"}, nil
		},
	}

	src := mcpcontract.EventSourceFunc(func(ctx context.Context, emit mcpcontract.ObservationSink) error {
		select {
		case obs := <-emitUrgent:
			emit(ctx, obs)
		case <-ctx.Done():
		}
		<-ctx.Done()
		return nil
	})

	var step atomic.Int32
	model := funcModel{fn: func(_ context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{
				{ID: "c1", Name: "m__one"},
				{ID: "c2", Name: "m__two"},
				{ID: "c3", Name: "m__three"},
			}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == llmcontract.RoleUser && strings.Contains(m.Content, "urgent skip") {
				sawUrgent.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), storecontract.TodoPending)
		var tcs []llmcontract.ToolCall
		for i, item := range pending {
			tcs = append(tcs, llmcontract.ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      todo.ToolComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &llmcontract.ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-skip", retryBackoff: 10 * time.Millisecond},
		timeline: st,
		todo:     st,
		model:    model,
		sources:  map[string]mcpcontract.EventSource{"ext": src},
		toolsets: map[string]toolset{"m": ts},
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("m__one did not start")
	}
	emitUrgent <- mcpcontract.Observation{EndpointID: "ext", EventID: "e-skip", EventName: "msg", Text: "urgent skip"}
	waitUntil(t, 1500*time.Millisecond, sawUrgent.Load, "expected urgent event handled immediately")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}

	mu.Lock()
	if strings.Join(executedCalls, ",") != "m__one" {
		mu.Unlock()
		t.Fatalf("expected only m__one executed, got %v", executedCalls)
	}
	mu.Unlock()

	st.mu.Lock()
	defer st.mu.Unlock()
	results := make(map[string]llmcontract.ToolResult)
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
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T1", Title: "pre-existing 1"})
	_, _ = st.CreateTodo(context.Background(), storecontract.TodoCreateInput{ID: "T2", Title: "pre-existing 2"})
	_, _, _ = st.EnqueueObservation(context.Background(), storecontract.ObservationRecord{EndpointID: "ext", EventID: "dup-1", EventName: "msg", Text: "already queued"})

	toolStarted := make(chan struct{})
	dupSent := make(chan struct{})
	emitDup := make(chan mcpcontract.Observation, 1)
	emitIdle := make(chan mcpcontract.Observation, 1)
	var toolDoneNormal, idleEventDone atomic.Bool

	fgOnly := foregroundOnlyPolicy(2 * time.Second)
	ts := funcToolset{
		specs: []llmcontract.ToolSpec{{Name: "ok__slow", Timeout: fgOnly}},
		fn: func(callCtx context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) {
			close(toolStarted)
			select {
			case <-time.After(120 * time.Millisecond):
				toolDoneNormal.Store(true)
				return llmcontract.ToolResult{ToolCallID: c.ID, Name: c.Name, Content: "normal-ok"}, nil
			case <-callCtx.Done():
				return llmcontract.ToolResult{}, callCtx.Err()
			}
		},
	}

	src := mcpcontract.EventSourceFunc(func(ctx context.Context, emit mcpcontract.ObservationSink) error {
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
	model := funcModel{fn: func(_ context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		n := step.Add(1)
		if n == 1 {
			return &llmcontract.ThinkResponse{ToolCalls: []llmcontract.ToolCall{{ID: "norm-1", Name: "ok__slow"}}}, nil
		}
		for _, m := range req.Messages {
			if m.Role == llmcontract.RoleUser && strings.Contains(m.Content, "arrived while idle") {
				idleEventDone.Store(true)
			}
		}
		pending, _ := st.ListTodos(context.Background(), storecontract.TodoPending)
		var tcs []llmcontract.ToolCall
		for i, item := range pending {
			tcs = append(tcs, llmcontract.ToolCall{
				ID:        fmt.Sprintf("ack-%d-%d", n, i),
				Name:      todo.ToolComplete,
				Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
			})
		}
		return &llmcontract.ThinkResponse{ToolCalls: tcs}, nil
	}}

	eng, err := newRunner(runnerDeps{
		cfg:      runnerConfig{botID: "b-no-spurious", retryBackoff: 10 * time.Millisecond},
		timeline: st,
		todo:     st,
		model:    model,
		sources:  map[string]mcpcontract.EventSource{"ext": src},
		toolsets: map[string]toolset{"ok": ts},
	})
	if err != nil {
		t.Fatalf("newRunner: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- eng.run(ctx) }()

	select {
	case <-toolStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("ok__slow did not start")
	}
	// 发送重复事件（newly==false），不得打断前台工具。
	emitDup <- mcpcontract.Observation{EndpointID: "ext", EventID: "dup-1", EventName: "msg", Text: "already queued"}
	<-dupSent
	waitUntil(t, 2*time.Second, toolDoneNormal.Load, "expected tool to finish normally without interruption")

	// 等待进入空闲后推送新事件，应照常在下一轮处理。
	waitUntil(t, 2*time.Second, func() bool {
		pending, _ := st.ListTodos(context.Background(), storecontract.TodoPending)
		return len(pending) == 0
	}, "expected queue idle")
	emitIdle <- mcpcontract.Observation{EndpointID: "ext", EventID: "idle-1", EventName: "msg", Text: "arrived while idle"}
	waitUntil(t, 2*time.Second, idleEventDone.Load, "expected idle event handled normally")

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("eng.run: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	var normRes llmcontract.ToolResult
	for _, m := range st.msgs {
		if m.ToolResult != nil && m.ToolResult.ToolCallID == "norm-1" {
			normRes = *m.ToolResult
		}
	}
	if normRes.IsError || normRes.Content != "normal-ok" {
		t.Fatalf("expected normal-ok result, got %+v", normRes)
	}
}
