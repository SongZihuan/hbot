package engine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type memSink struct {
	mu   sync.Mutex
	recs []sinkRec
}

type sinkRec struct {
	event string
	attrs map[string]any
}

func (s *memSink) Emit(event string, attrs ...slog.Attr) {
	rec := sinkRec{event: event, attrs: map[string]any{}}
	for _, attr := range attrs {
		rec.attrs[attr.Key] = attr.Value.Any()
	}
	s.mu.Lock()
	s.recs = append(s.recs, rec)
	s.mu.Unlock()
}

func (s *memSink) eventsNamed(name string) []sinkRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sinkRec
	for _, rec := range s.recs {
		if rec.event == name {
			out = append(out, rec)
		}
	}
	return out
}

func TestRoundMessagesSkipUnchangedSummary(t *testing.T) {
	st := newMemStore()
	st.sum = &TimelineSummary{Summary: "old work", CompactedUpTo: 1}
	sink := &memSink{}
	eng, err := New(Deps{
		Config:   Config{BotID: "b-sum", RetryBackoff: 5 * time.Millisecond},
		Timeline: st, Todo: st, Events: sink,
		Model: funcModel{fn: func(context.Context, ThinkRequest) (*ThinkResponse, error) {
			return &ThinkResponse{Content: "noted"}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnqueueObservation(context.Background(), Observation{EndpointID: "ext", EventID: "e1", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	pending, err := st.ListTodos(context.Background(), TodoPending)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.runStep(context.Background(), pending, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := eng.runStep(context.Background(), pending, nil); err != nil {
		t.Fatal(err)
	}
	rounds := sink.eventsNamed(eventRoundMessages)
	if len(rounds) != 2 {
		t.Fatalf("round_messages=%d", len(rounds))
	}
	second, _ := rounds[1].attrs[fieldMessages].([]Message)
	for _, msg := range second {
		if msg.ID != 0 {
			continue
		}
		if strings.Contains(msg.Content, "old work") || strings.Contains(msg.Content, "[Pending Todos:") {
			t.Fatalf("unchanged ephemeral message relogged: %+v", second)
		}
	}
}

func TestFailedRoundKeepsMessageDelta(t *testing.T) {
	st := newMemStore()
	if _, err := st.AppendTimeline(context.Background(), Message{Role: RoleUser, Content: "persist-me"}); err != nil {
		t.Fatal(err)
	}
	sink := &memSink{}
	var calls int
	eng, err := New(Deps{
		Config:   Config{BotID: "b-fail", RetryBackoff: 5 * time.Millisecond},
		Timeline: st, Todo: st, Events: sink,
		Model: funcModel{fn: func(context.Context, ThinkRequest) (*ThinkResponse, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("boom")
			}
			return &ThinkResponse{Content: "ok"}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.EnqueueObservation(context.Background(), Observation{EndpointID: "ext", EventID: "e1", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListTodos(context.Background(), TodoPending)
	if err := eng.runStep(context.Background(), pending, nil); err == nil {
		t.Fatal("expected generate failure")
	}
	if err := eng.runStep(context.Background(), pending, nil); err != nil {
		t.Fatal(err)
	}
	rounds := sink.eventsNamed(eventRoundMessages)
	if len(rounds) != 2 {
		t.Fatalf("round_messages=%d", len(rounds))
	}
	added, _ := rounds[1].attrs[fieldMessages].([]Message)
	found := false
	for _, msg := range added {
		if msg.Content == "persist-me" {
			found = true
		}
	}
	if !found {
		t.Fatalf("successful retry omitted timeline message: %+v", added)
	}
}

func TestBackgroundJobIDIgnoresStatusLookup(t *testing.T) {
	status, _ := json.Marshal(Job{ID: "J1", Status: JobRunning, ToolName: "work__slow"})
	if got := backgroundJobID(ToolResult{Content: string(status)}); got != "" {
		t.Fatalf("job status lookup treated as handoff: %q", got)
	}
	receipt, _ := json.Marshal(jobReceipt{
		JobID: "J1", Status: JobRunning, ToolName: "work__slow",
		BackgroundTimeout: "10m", Message: "任务已转入后台运行",
	})
	if got := backgroundJobID(ToolResult{Content: string(receipt)}); got != "J1" {
		t.Fatalf("receipt job_id=%q", got)
	}
}

func TestToolErrorFieldIsTruncated(t *testing.T) {
	sink := &memSink{}
	eng := &Engine{events: sink}
	long := strings.Repeat("e", maxEventPayloadBytes+32)
	eng.emitToolResult(ToolCall{ID: "c1", Name: "x"}, ToolResult{Content: long, IsError: true})
	recs := sink.eventsNamed(eventToolResult)
	if len(recs) != 1 {
		t.Fatalf("tool_result=%d", len(recs))
	}
	errText, _ := recs[0].attrs[fieldError].(string)
	if len(errText) > maxEventPayloadBytes+len("\n...[truncated]") {
		t.Fatalf("error field not truncated: %d", len(errText))
	}
}

func TestSkippedToolDoesNotEmitStart(t *testing.T) {
	st := newMemStore()
	sink := &memSink{}
	started := make(chan struct{})
	release := make(chan struct{})
	eng, err := New(Deps{
		Config:   Config{BotID: "b-skip-ev", ActionTimeout: 2 * time.Second, RetryBackoff: 5 * time.Millisecond},
		Timeline: st, Todo: st, Events: sink,
		Model: funcModel{fn: func(context.Context, ThinkRequest) (*ThinkResponse, error) {
			return &ThinkResponse{Content: "ok"}, nil
		}},
		Toolsets: map[string]Toolset{"m": funcToolset{
			specs: []ToolSpec{{Name: "m__one"}, {Name: "m__two"}},
			fn: func(ctx context.Context, call ToolCall) (ToolResult, error) {
				if call.Name == "m__one" {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return ToolResult{Content: "ok"}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- eng.runToolCalls(context.Background(), []ToolCall{
			{ID: "c1", Name: "m__one"},
			{ID: "c2", Name: "m__two"},
		})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first tool did not start")
	}
	eng.signalWake()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	starts := sink.eventsNamed(eventToolStart)
	if len(starts) != 1 {
		t.Fatalf("tool_start=%d, want only the executed call", len(starts))
	}
	if starts[0].attrs[fieldToolCallID] != "c1" {
		t.Fatalf("started %v", starts[0].attrs[fieldToolCallID])
	}
}

func TestTodoInIncludesSourceAndSender(t *testing.T) {
	st := newMemStore()
	sink := &memSink{}
	eng, err := New(Deps{
		Config:   Config{BotID: "b-todo-src", RetryBackoff: 5 * time.Millisecond},
		Timeline: st, Todo: st, Events: sink,
		Model: funcModel{fn: func(context.Context, ThinkRequest) (*ThinkResponse, error) {
			return &ThinkResponse{Content: "noted"}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"from_nick":"alice","text":"hi"}`)
	if _, _, err := st.EnqueueObservation(context.Background(), Observation{
		EndpointID: "irc", EventID: "irc-1", EventName: "message", Text: "hi", RawData: raw,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.loadPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	recs := sink.eventsNamed(eventTodoIn)
	if len(recs) != 1 {
		t.Fatalf("todo_in=%d", len(recs))
	}
	if recs[0].attrs[fieldSource] != "irc" {
		t.Fatalf("source=%v", recs[0].attrs[fieldSource])
	}
	if recs[0].attrs[fieldSender] != "alice" {
		t.Fatalf("sender=%v", recs[0].attrs[fieldSender])
	}
}
