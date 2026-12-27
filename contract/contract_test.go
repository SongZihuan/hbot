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
