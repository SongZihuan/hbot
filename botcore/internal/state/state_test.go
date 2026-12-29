package state

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestSQLiteStoreV3Persistence(t *testing.T) {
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

	// 时间线追加与压缩。
	id1, err := s.AppendTimeline(ctx, engine.Message{Role: engine.RoleUser, Content: "msg-1"})
	if err != nil {
		t.Fatalf("AppendTimeline 1: %v", err)
	}
	id2, err := s.AppendTimeline(ctx, engine.Message{Role: engine.RoleAssistant, Content: "msg-2"})
	if err != nil {
		t.Fatalf("AppendTimeline 2: %v", err)
	}
	if id2 <= id1 {
		t.Fatalf("expected increasing timeline IDs, got %d then %d", id1, id2)
	}
	if err := s.CompactTimeline(ctx, id1, engine.TimelineSummary{
		Summary:       "compacted msg-1",
		CompactedUpTo: id1,
		StepCount:     1,
	}); err != nil {
		t.Fatalf("CompactTimeline: %v", err)
	}

	// Inbox 原子入队、去重并推进 cursor。
	inboxID1, newly, err := s.EnqueueInbox(ctx, engine.InboxRecord{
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
	inboxIDDup, newlyDup, err := s.EnqueueInbox(ctx, engine.InboxRecord{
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

	// 失败次数达到 maxAttempts 后转为 dead。
	inboxID2, newly2, err := s.EnqueueInbox(ctx, engine.InboxRecord{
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
	unread, err := s.ListInbox(ctx, engine.InboxUnread, 10)
	if err != nil || len(unread) != 2 {
		t.Fatalf("expected 2 unread after 1 failure, got %+v err=%v", unread, err)
	}
	if err := s.RecordInboxFailure(ctx, []int64{inboxID2}, "err-2", 2); err != nil {
		t.Fatalf("RecordInboxFailure 2: %v", err)
	}
	dead, err := s.ListInbox(ctx, engine.InboxDead, 10)
	if err != nil || len(dead) != 1 || dead[0].ID != inboxID2 || dead[0].LastError != "err-2" {
		t.Fatalf("expected inboxID2 dead, got %+v err=%v", dead, err)
	}
	if err := s.MarkInboxRead(ctx, []int64{inboxID1}); err != nil {
		t.Fatalf("MarkInboxRead: %v", err)
	}

	// Starlark 程序读写与版本递增。
	ver1, err := s.PutProgram(ctx, "main", "def on_event(s, e): return []")
	if err != nil || ver1 != 1 {
		t.Fatalf("PutProgram v1: ver=%d err=%v", ver1, err)
	}
	ver2, err := s.PutProgram(ctx, "main", "def on_event(s, e): return [{'kind': 'think'}]")
	if err != nil || ver2 != 2 {
		t.Fatalf("PutProgram v2: ver=%d err=%v", ver2, err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 重新打开确认全部持久化。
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
	readItems, err := s2.ListInbox(ctx, engine.InboxRead, 10)
	if err != nil || len(readItems) != 1 || readItems[0].ID != inboxID1 {
		t.Fatalf("unexpected read inbox: %+v err=%v", readItems, err)
	}
	prog, err := s2.GetProgram(ctx, "main")
	if err != nil || prog == nil || prog.Version != 2 || prog.Source != "def on_event(s, e): return [{'kind': 'think'}]" {
		t.Fatalf("unexpected program: %+v err=%v", prog, err)
	}
	if err := s2.DeleteProgram(ctx, "main"); err != nil {
		t.Fatalf("DeleteProgram: %v", err)
	}
	prog, err = s2.GetProgram(ctx, "main")
	if err != nil || prog != nil {
		t.Fatalf("expected nil program after delete, got %+v err=%v", prog, err)
	}
}
