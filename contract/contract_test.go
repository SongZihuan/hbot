package contract_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

func TestEventPollRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	orig := contract.EventPollResult{
		Events: []contract.EventEnvelope{
			{
				EventID:   "evt-1",
				EventName: "telegram.message.received",
				Cursor:    "42",
				Timestamp: now,
				Data:      json.RawMessage(`{"chat_id":123,"text":"hello"}`),
			},
		},
		NextCursor: "42",
		HasMore:    false,
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var got contract.EventPollResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(got.Events) != 1 || got.Events[0].EventID != "evt-1" || got.NextCursor != "42" {
		t.Fatalf("unexpected result: %+v", got)
	}
	if !got.Events[0].Timestamp.Equal(now) {
		t.Fatalf("timestamp mismatch: got %v want %v", got.Events[0].Timestamp, now)
	}
}

func TestModelRequestRoundTrip(t *testing.T) {
	req := contract.ModelRequest{
		System: "You are a helpful bot.",
		Messages: []contract.Message{
			{Role: contract.RoleUser, Content: "ping"},
			{
				Role: contract.RoleAssistant,
				ToolCalls: []contract.ToolCall{
					{ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{"msg":"hi"}`)},
				},
			},
			{
				Role: contract.RoleTool,
				ToolResult: &contract.ToolResult{
					ToolCallID: "call-1",
					Name:       "echo",
					Content:    "hi",
				},
			},
		},
		Tools: []contract.ToolSpec{
			{Name: "echo", Description: "Echo input", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		MaxTokens: 256,
	}

	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got contract.ModelRequest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Messages) != 3 || got.Messages[1].ToolCalls[0].ID != "call-1" || got.Messages[2].ToolResult.Content != "hi" {
		t.Fatalf("unexpected model request: %+v", got)
	}
}

func TestSingleMindContractRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)

	ev := contract.InboxEvent{
		ID:         7,
		EndpointID: "tg",
		EventID:    "tg-1",
		EventName:  "telegram.message.received",
		Cursor:     "101",
		Text:       "hello",
		RawData:    json.RawMessage(`{"chat_id":1,"text":"hello"}`),
		Status:     contract.InboxUnread,
		Policy:     "inject",
		Attempts:   1,
		Timestamp:  now,
		ReceivedAt: now,
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal InboxEvent: %v", err)
	}
	var gotEv contract.InboxEvent
	if err := json.Unmarshal(rawEv, &gotEv); err != nil {
		t.Fatalf("unmarshal InboxEvent: %v", err)
	}
	if gotEv.ID != 7 || gotEv.Status != contract.InboxUnread || gotEv.Cursor != "101" {
		t.Fatalf("unexpected InboxEvent: %+v", gotEv)
	}

	hook := contract.HookSpec{
		ID:           "wake_notes",
		Slot:         contract.HookBeforeWake,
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
	var gotHook contract.HookSpec
	if err := json.Unmarshal(rawHook, &gotHook); err != nil {
		t.Fatalf("unmarshal HookSpec: %v", err)
	}
	if !gotHook.Slot.Valid() || gotHook.Tool != "notes__search" || gotHook.Order != 10 {
		t.Fatalf("unexpected HookSpec: %+v", gotHook)
	}

	routine := contract.RoutineSpec{
		Name:           "wake_brief",
		Description:    "summary before wake",
		InputSchema:    json.RawMessage(`{"type":"object"}`),
		Steps:          []contract.RoutineStep{{ID: "t", Tool: "clock__now", Args: json.RawMessage(`{}`), OnError: "continue"}},
		OutputTemplate: "Now: {{steps.t}}",
		UpdatedAt:      now,
	}
	rawRoutine, err := json.Marshal(routine)
	if err != nil {
		t.Fatalf("marshal RoutineSpec: %v", err)
	}
	var gotRoutine contract.RoutineSpec
	if err := json.Unmarshal(rawRoutine, &gotRoutine); err != nil {
		t.Fatalf("unmarshal RoutineSpec: %v", err)
	}
	if gotRoutine.Name != "wake_brief" || len(gotRoutine.Steps) != 1 || gotRoutine.Steps[0].OnError != "continue" {
		t.Fatalf("unexpected RoutineSpec: %+v", gotRoutine)
	}

	sum := contract.TimelineSummary{
		Summary:       "did stuff",
		CompactedUpTo: 12,
		StepCount:     5,
		UpdatedAt:     now,
	}
	rawSum, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal TimelineSummary: %v", err)
	}
	var gotSum contract.TimelineSummary
	if err := json.Unmarshal(rawSum, &gotSum); err != nil {
		t.Fatalf("unmarshal TimelineSummary: %v", err)
	}
	if gotSum.CompactedUpTo != 12 || gotSum.StepCount != 5 || gotSum.Summary != "did stuff" {
		t.Fatalf("unexpected TimelineSummary: %+v", gotSum)
	}
}
