package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestBudgetTracker(t *testing.T) {
	bt := NewBudgetTracker(Budget{MaxSteps: 2, MaxTokens: 100, Timeout: time.Second})
	if err := bt.CheckStep(context.Background()); err != nil {
		t.Fatalf("step 1 unexpected err: %v", err)
	}
	if err := bt.AddTokens(60); err != nil {
		t.Fatalf("tokens 60 unexpected err: %v", err)
	}
	if err := bt.CheckStep(context.Background()); err != nil {
		t.Fatalf("step 2 unexpected err: %v", err)
	}
	if err := bt.CheckStep(context.Background()); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on step 3, got %v", err)
	}
	if err := bt.AddTokens(50); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on tokens 110, got %v", err)
	}
}

func TestCapabilityRegistry(t *testing.T) {
	reg := NewCapabilityRegistry()
	reg.ReplaceEndpointTools("tg", []ToolSpec{
		{Name: "send_message", Description: "send", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "ping", Description: "ping"},
	})

	specs := reg.ToolSpecs()
	if len(specs) != 2 || specs[0].Name != "tg__ping" || specs[1].Name != "tg__send_message" {
		t.Fatalf("unexpected specs: %+v", specs)
	}

	b, err := reg.Resolve("tg__send_message")
	if err != nil || b.EndpointID != "tg" || b.OriginalName != "send_message" {
		t.Fatalf("unexpected binding: %+v, err=%v", b, err)
	}

	// Replacing tools removes stale ones.
	reg.ReplaceEndpointTools("tg", []ToolSpec{
		{Name: "reply", Description: "reply"},
	})
	if _, err := reg.Resolve("tg__send_message"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for removed tool, got %v", err)
	}
	if _, err := reg.Resolve("tg__reply"); err != nil {
		t.Fatalf("expected tg__reply to exist, got %v", err)
	}
}

func TestModelRequestRoundTrip(t *testing.T) {
	req := ModelRequest{
		System: "You are a helpful bot.",
		Messages: []Message{
			{Role: RoleUser, Content: "ping"},
			{
				Role: RoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{"msg":"hi"}`)},
				},
			},
			{
				Role: RoleTool,
				ToolResult: &ToolResult{
					ToolCallID: "call-1",
					Name:       "echo",
					Content:    "hi",
				},
			},
		},
		Tools: []ToolSpec{
			{Name: "echo", Description: "Echo input", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		MaxTokens: 256,
	}

	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got ModelRequest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Messages) != 3 || got.Messages[1].ToolCalls[0].ID != "call-1" || got.Messages[2].ToolResult.Content != "hi" {
		t.Fatalf("unexpected model request: %+v", got)
	}
}

func TestSingleMindContractRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	ev := InboxEvent{
		ID:         7,
		EndpointID: "tg",
		EventID:    "tg-1",
		EventName:  "telegram.message.received",
		Cursor:     "101",
		Text:       "hello",
		RawData:    json.RawMessage(`{"chat_id":1,"text":"hello"}`),
		Status:     InboxUnread,
		Policy:     "inject",
		Attempts:   1,
		Timestamp:  now,
		ReceivedAt: now,
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal InboxEvent: %v", err)
	}
	var gotEv InboxEvent
	if err := json.Unmarshal(rawEv, &gotEv); err != nil {
		t.Fatalf("unmarshal InboxEvent: %v", err)
	}
	if gotEv.ID != 7 || gotEv.Status != InboxUnread || gotEv.Cursor != "101" {
		t.Fatalf("unexpected InboxEvent: %+v", gotEv)
	}

	hook := HookSpec{
		ID:           "wake_notes",
		Slot:         HookBeforeWake,
		Tool:         "notes__search",
		ArgsTemplate: json.RawMessage(`{"query":"{{event.text}}"}`),
		Order:        10,
		TimeoutMs:    3000,
		MaxBytes:     4096,
		UpdatedAt:    now,
	}
	rawHook, err := json.Marshal(hook)
	if err != nil {
		t.Fatalf("marshal HookSpec: %v", err)
	}
	var gotHook HookSpec
	if err := json.Unmarshal(rawHook, &gotHook); err != nil {
		t.Fatalf("unmarshal HookSpec: %v", err)
	}
	if !gotHook.Slot.Valid() || gotHook.Tool != "notes__search" || gotHook.Order != 10 {
		t.Fatalf("unexpected HookSpec: %+v", gotHook)
	}

	routine := RoutineSpec{
		Name:           "wake_brief",
		Description:    "summary before wake",
		InputSchema:    json.RawMessage(`{"type":"object"}`),
		Steps:          []RoutineStep{{ID: "t", Tool: "clock__now", Args: json.RawMessage(`{}`), OnError: "continue"}},
		OutputTemplate: "Now: {{steps.t}}",
		UpdatedAt:      now,
	}
	rawRoutine, err := json.Marshal(routine)
	if err != nil {
		t.Fatalf("marshal RoutineSpec: %v", err)
	}
	var gotRoutine RoutineSpec
	if err := json.Unmarshal(rawRoutine, &gotRoutine); err != nil {
		t.Fatalf("unmarshal RoutineSpec: %v", err)
	}
	if gotRoutine.Name != "wake_brief" || len(gotRoutine.Steps) != 1 || gotRoutine.Steps[0].OnError != "continue" {
		t.Fatalf("unexpected RoutineSpec: %+v", gotRoutine)
	}

	sum := TimelineSummary{
		Summary:       "did stuff",
		CompactedUpTo: 12,
		StepCount:     5,
		UpdatedAt:     now,
	}
	rawSum, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal TimelineSummary: %v", err)
	}
	var gotSum TimelineSummary
	if err := json.Unmarshal(rawSum, &gotSum); err != nil {
		t.Fatalf("unmarshal TimelineSummary: %v", err)
	}
	if gotSum.CompactedUpTo != 12 || gotSum.StepCount != 5 || gotSum.Summary != "did stuff" {
		t.Fatalf("unexpected TimelineSummary: %+v", gotSum)
	}
}
