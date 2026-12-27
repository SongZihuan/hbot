package memory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/contract"
)

func TestSQLiteStoreV2Persistence(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	s, err := Open("bot-1", dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, manifestFileName)); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, memoryDirName)); err != nil {
		t.Fatalf("memory dir missing: %v", err)
	}

	// Timeline append & compaction.
	id1, err := s.AppendTimeline(ctx, contract.Message{Role: contract.RoleUser, Content: "msg-1"})
	if err != nil {
		t.Fatalf("AppendTimeline 1: %v", err)
	}
	id2, err := s.AppendTimeline(ctx, contract.Message{Role: contract.RoleAssistant, Content: "msg-2"})
	if err != nil {
		t.Fatalf("AppendTimeline 2: %v", err)
	}
	if id2 <= id1 {
		t.Fatalf("expected increasing timeline IDs, got %d then %d", id1, id2)
	}
	if err := s.CompactTimeline(ctx, id1, contract.TimelineSummary{
		Summary:       "compacted msg-1",
		CompactedUpTo: id1,
		StepCount:     1,
	}); err != nil {
		t.Fatalf("CompactTimeline: %v", err)
	}

	// Atomic inbox enqueue, dedup, and cursor advance.
	inboxID1, newly, err := s.EnqueueInbox(ctx, contract.InboxEvent{
		EndpointID: "tg",
		EventID:    "evt-1",
		EventName:  "telegram.message.received",
		Cursor:     "10",
		Text:       "hello",
		RawData:    json.RawMessage(`{"text":"hello"}`),
	})
	if err != nil || !newly || inboxID1 <= 0 {
		t.Fatalf("expected new inbox event, got id=%d newly=%v err=%v", inboxID1, newly, err)
	}
	// Duplicate event still advances cursor!
	inboxIDDup, newlyDup, err := s.EnqueueInbox(ctx, contract.InboxEvent{
		EndpointID: "tg",
		EventID:    "evt-1",
		EventName:  "telegram.message.received",
		Cursor:     "11",
		Text:       "hello dup",
	})
	if err != nil || newlyDup || inboxIDDup != 0 {
		t.Fatalf("expected dup false, got id=%d newly=%v err=%v", inboxIDDup, newlyDup, err)
	}
	cur, err := s.GetEventCursor(ctx, "tg", "telegram.message.received")
	if err != nil || cur != "11" {
		t.Fatalf("expected cursor 11 after atomic enqueue, got %q err=%v", cur, err)
	}

	// Failure tracking transitions to dead after maxAttempts.
	inboxID2, newly2, err := s.EnqueueInbox(ctx, contract.InboxEvent{
		EndpointID: "tg",
		EventID:    "evt-2",
		EventName:  "telegram.message.received",
		Cursor:     "12",
		Text:       "flaky",
	})
	if err != nil || !newly2 {
		t.Fatalf("EnqueueInbox 2: newly=%v err=%v", newly2, err)
	}
	if err := s.RecordInboxFailure(ctx, []int64{inboxID2}, "err-1", 2); err != nil {
		t.Fatalf("RecordInboxFailure 1: %v", err)
	}
	unread, err := s.ListInbox(ctx, contract.InboxUnread, 10)
	if err != nil || len(unread) != 2 {
		t.Fatalf("expected 2 unread after 1 failure, got %+v err=%v", unread, err)
	}
	if err := s.RecordInboxFailure(ctx, []int64{inboxID2}, "err-2", 2); err != nil {
		t.Fatalf("RecordInboxFailure 2: %v", err)
	}
	dead, err := s.ListInbox(ctx, contract.InboxDead, 10)
	if err != nil || len(dead) != 1 || dead[0].ID != inboxID2 || dead[0].LastError != "err-2" {
		t.Fatalf("expected inboxID2 dead, got %+v err=%v", dead, err)
	}
	if err := s.MarkInboxRead(ctx, []int64{inboxID1}); err != nil {
		t.Fatalf("MarkInboxRead: %v", err)
	}

	// Hooks and routines.
	if err := s.PutHook(ctx, contract.HookSpec{
		ID:           "h2",
		Slot:         contract.HookBeforeWake,
		Tool:         "clock__now",
		ArgsTemplate: json.RawMessage(`{}`),
		Order:        20,
	}); err != nil {
		t.Fatalf("PutHook h2: %v", err)
	}
	if err := s.PutHook(ctx, contract.HookSpec{
		ID:           "h1",
		Slot:         contract.HookBeforeWake,
		Tool:         "workboard__list",
		ArgsTemplate: json.RawMessage(`{"status":"active"}`),
		Order:        10,
	}); err != nil {
		t.Fatalf("PutHook h1: %v", err)
	}
	if err := s.PutRoutine(ctx, contract.RoutineSpec{
		Name:           "brief",
		Description:    "wake brief",
		Steps:          []contract.RoutineStep{{ID: "t", Tool: "clock__now", Args: json.RawMessage(`{}`)}},
		OutputTemplate: "{{steps.t}}",
	}); err != nil {
		t.Fatalf("PutRoutine: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen and verify everything persisted.
	s2, err := Open("bot-1", dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()

	msgs, err := s2.ListActiveTimeline(ctx, 10)
	if err != nil || len(msgs) != 1 || msgs[0].ID != id2 || msgs[0].Content != "msg-2" {
		t.Fatalf("unexpected active timeline: %+v err=%v", msgs, err)
	}
	sum, err := s2.LoadSummary(ctx)
	if err != nil || sum == nil || sum.Summary != "compacted msg-1" || sum.CompactedUpTo != id1 {
		t.Fatalf("unexpected summary: %+v err=%v", sum, err)
	}
	readItems, err := s2.ListInbox(ctx, contract.InboxRead, 10)
	if err != nil || len(readItems) != 1 || readItems[0].ID != inboxID1 {
		t.Fatalf("unexpected read inbox: %+v err=%v", readItems, err)
	}
	hooks, err := s2.ListHooks(ctx, contract.HookBeforeWake)
	if err != nil || len(hooks) != 2 || hooks[0].ID != "h1" || hooks[1].ID != "h2" {
		t.Fatalf("unexpected hooks: %+v err=%v", hooks, err)
	}
	if err := s2.DeleteHook(ctx, "h1"); err != nil {
		t.Fatalf("DeleteHook: %v", err)
	}
	hooks, _ = s2.ListHooks(ctx, "")
	if len(hooks) != 1 || hooks[0].ID != "h2" {
		t.Fatalf("unexpected hooks after delete: %+v", hooks)
	}
	routines, err := s2.ListRoutines(ctx)
	if err != nil || len(routines) != 1 || routines[0].Name != "brief" {
		t.Fatalf("unexpected routines: %+v err=%v", routines, err)
	}
	if err := s2.DeleteRoutine(ctx, "brief"); err != nil {
		t.Fatalf("DeleteRoutine: %v", err)
	}
	routines, _ = s2.ListRoutines(ctx)
	if len(routines) != 0 {
		t.Fatalf("expected 0 routines after delete, got %+v", routines)
	}
}
