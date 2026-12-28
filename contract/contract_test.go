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
