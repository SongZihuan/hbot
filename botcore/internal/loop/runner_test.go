package loop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/SongZihuan/hbot/botcore/internal/memory"
	"github.com/SongZihuan/hbot/contract"
)

type scriptModel struct {
	calls int
	fn    func(step int, req contract.ModelRequest) (*contract.ModelResponse, error)
}

func (m *scriptModel) Generate(_ context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	m.calls++
	return m.fn(m.calls, req)
}

type fakeHub struct {
	tools  []contract.ToolSpec
	callFn func(name string, args []byte) (contract.ToolResult, error)
}

func (h *fakeHub) Start(_ context.Context) error  { return nil }
func (h *fakeHub) ListTools() []contract.ToolSpec { return h.tools }
func (h *fakeHub) CallTool(_ context.Context, name string, args []byte) (contract.ToolResult, error) {
	return h.callFn(name, args)
}
func (h *fakeHub) Events() <-chan core.IncomingEvent { return nil }
func (h *fakeHub) Close() error                      { return nil }

func TestRunnerToolLoopAndDedup(t *testing.T) {
	ctx := context.Background()
	store, err := memory.Open("b1", t.TempDir())
	if err != nil {
		t.Fatalf("open memory: %v", err)
	}
	defer func() { _ = store.Close() }()

	model := &scriptModel{
		fn: func(step int, req contract.ModelRequest) (*contract.ModelResponse, error) {
			if step == 1 {
				return &contract.ModelResponse{
					ToolCalls:  []contract.ToolCall{{ID: "c1", Name: "ep__fail", Arguments: json.RawMessage(`{}`)}},
					Usage:      contract.Usage{TotalTokens: 10},
					StopReason: contract.StopReasonToolUse,
				}, nil
			}
			// Tool error should be fed back to model cleanly.
			last := req.Messages[len(req.Messages)-1]
			if last.ToolResult == nil || !last.ToolResult.IsError {
				t.Fatalf("expected error ToolResult, got %+v", last)
			}
			return &contract.ModelResponse{
				Content:    "recovered",
				Usage:      contract.Usage{TotalTokens: 15},
				StopReason: contract.StopReasonEndTurn,
			}, nil
		},
	}

	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__fail"}},
		callFn: func(_ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{}, errors.New("boom")
		},
	}

	r := NewRunner(Config{MaxSteps: 4, MaxTokens: 100}, model, store, hub, nil)
	ev := core.IncomingEvent{
		EndpointID: "ep",
		EventID:    "e1",
		EventName:  "msg",
		Cursor:     "5",
		SessionID:  "ep:s1",
		Text:       "try it",
		Timestamp:  time.Now().UTC(),
	}
	if err := r.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	if model.calls != 2 {
		t.Fatalf("expected 2 model calls, got %d", model.calls)
	}

	// Duplicate event should be skipped.
	if err := r.HandleEvent(ctx, ev); err != nil {
		t.Fatalf("HandleEvent dup: %v", err)
	}
	if model.calls != 2 {
		t.Fatalf("expected dup event skipped, got %d model calls", model.calls)
	}

	cur, err := store.GetEventCursor(ctx, "ep", "msg")
	if err != nil || cur != "5" {
		t.Fatalf("expected cursor 5, got %q err=%v", cur, err)
	}
}

func TestRunnerBudgetExceeded(t *testing.T) {
	model := &scriptModel{
		fn: func(_ int, _ contract.ModelRequest) (*contract.ModelResponse, error) {
			return &contract.ModelResponse{
				ToolCalls:  []contract.ToolCall{{ID: "c", Name: "ep__noop"}},
				StopReason: contract.StopReasonToolUse,
			}, nil
		},
	}
	hub := &fakeHub{
		tools: []contract.ToolSpec{{Name: "ep__noop"}},
		callFn: func(_ string, _ []byte) (contract.ToolResult, error) {
			return contract.ToolResult{Content: "ok"}, nil
		},
	}
	r := NewRunner(Config{MaxSteps: 2}, model, nil, hub, nil)
	err := r.HandleEvent(context.Background(), core.IncomingEvent{Text: "loop forever"})
	if !errors.Is(err, contract.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
}
