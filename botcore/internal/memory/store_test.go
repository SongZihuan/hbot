package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/contract"
)

func TestSQLiteStorePersistence(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	s, err := Open("bot-1", dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, manifestFileName)); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}

	if err := s.AppendMessage(ctx, "s1", contract.Message{Role: contract.RoleUser, Content: "hello"}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if err := s.AppendMessage(ctx, "s1", contract.Message{Role: contract.RoleAssistant, Content: "hi there"}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if err := s.SaveCheckpoint(ctx, contract.Checkpoint{SessionID: "s1", Summary: "greeted", LastEventID: "e1", StepCount: 1}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := s.PutMemory(ctx, contract.MemoryEntry{Key: "prefs", Title: "User Preferences", Content: "Prefers concise Go code"}); err != nil {
		t.Fatalf("PutMemory: %v", err)
	}
	if err := s.SaveEventCursor(ctx, contract.EventCursor{EndpointID: "tg", EventName: "msg", Cursor: "10"}); err != nil {
		t.Fatalf("SaveEventCursor: %v", err)
	}
	newly, err := s.MarkEventSeen(ctx, "tg", "evt-1")
	if err != nil || !newly {
		t.Fatalf("expected newly seen event, got %v err=%v", newly, err)
	}
	newly, err = s.MarkEventSeen(ctx, "tg", "evt-1")
	if err != nil || newly {
		t.Fatalf("expected duplicate event false, got %v err=%v", newly, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen from disk to confirm durability.
	s2, err := Open("bot-1", dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()

	msgs, err := s2.ListMessages(ctx, "s1", 10)
	if err != nil || len(msgs) != 2 || msgs[0].Content != "hello" || msgs[1].Content != "hi there" {
		t.Fatalf("unexpected messages: %+v err=%v", msgs, err)
	}
	cp, err := s2.LoadCheckpoint(ctx, "s1")
	if err != nil || cp == nil || cp.Summary != "greeted" || cp.LastEventID != "e1" {
		t.Fatalf("unexpected checkpoint: %+v err=%v", cp, err)
	}
	cur, err := s2.GetEventCursor(ctx, "tg", "msg")
	if err != nil || cur != "10" {
		t.Fatalf("unexpected cursor: %q err=%v", cur, err)
	}
	hits, err := s2.SearchMemory(ctx, "concise", 5)
	if err != nil || len(hits) != 1 || hits[0].Key != "prefs" {
		t.Fatalf("unexpected search hits: %+v err=%v", hits, err)
	}
}
