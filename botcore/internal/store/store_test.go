package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestStorePersistence(t *testing.T) {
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

	// Memory 读写、编辑、追加与关键词检索。
	if _, err := s.WriteMemory(ctx, "AGENTS.md", "# Rules\nAlways verify."); err != nil {
		t.Fatalf("WriteMemory: %v", err)
	}
	if _, err := s.EditMemory(ctx, engine.MemoryEditInput{Name: "AGENTS.md", OldText: "Always verify.", NewText: "Always verify thoroughly."}); err != nil {
		t.Fatalf("EditMemory: %v", err)
	}
	if _, err := s.AppendMemory(ctx, "AGENTS.md", "Rule 2: concise."); err != nil {
		t.Fatalf("AppendMemory: %v", err)
	}
	if _, err := s.WriteMemory(ctx, "../escape", "bad"); err == nil {
		t.Fatal("expected path traversal rejection")
	}

	// Todo 增改完查与落盘 todo.json。
	created, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "Submit PR #12", NotifyTarget: "tg:1001"})
	if err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, todoFileName)); err != nil {
		t.Fatalf("todo.json missing: %v", err)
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
	txt, err := s2.ReadMemory(ctx, "", []string{"AGENTS.md"})
	if err != nil || !strings.Contains(txt, "Always verify thoroughly.") || !strings.Contains(txt, "Rule 2: concise.") {
		t.Fatalf("unexpected memory content: %q err=%v", txt, err)
	}
	hits, err := s2.SearchMemory(ctx, "thoroughly", 5)
	if err != nil || len(hits) != 1 || hits[0].Name != "AGENTS.md" {
		t.Fatalf("unexpected memory search hits: %+v err=%v", hits, err)
	}
	active, err := s2.ListTodos(ctx, "active")
	if err != nil || len(active) != 1 || active[0].Title != "Submit PR #12" {
		t.Fatalf("unexpected active todos: %+v err=%v", active, err)
	}
	if _, err := s2.CompleteTodo(ctx, created.ID, "merged"); err != nil {
		t.Fatalf("CompleteTodo: %v", err)
	}
	active, err = s2.ListTodos(ctx, "active")
	if err != nil || len(active) != 0 {
		t.Fatalf("expected no active todos after complete, got %+v err=%v", active, err)
	}
}
