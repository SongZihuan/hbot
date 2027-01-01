package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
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
	id1, err := s.AppendTimeline(ctx, llmcontract.Message{Role: llmcontract.RoleUser, Content: "msg-1"})
	if err != nil {
		t.Fatalf("AppendTimeline 1: %v", err)
	}
	id2, err := s.AppendTimeline(ctx, llmcontract.Message{Role: llmcontract.RoleAssistant, Content: "msg-2"})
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

	// 外部观察原子入队、去重并推进 cursor。
	item1, newly, err := s.EnqueueObservation(ctx, mcpcontract.Observation{
		EndpointID: "tg",
		EventID:    "evt-1",
		EventName:  "telegram.message.received",
		Cursor:     "10",
		Text:       "hello",
		RawData:    json.RawMessage(`{"text":"hello"}`),
	})
	if err != nil || !newly || item1.ID == "" || item1.Status != engine.TodoPending {
		t.Fatalf("expected new todo item, got item=%+v newly=%v err=%v", item1, newly, err)
	}
	itemDup, newlyDup, err := s.EnqueueObservation(ctx, mcpcontract.Observation{
		EndpointID: "tg",
		EventID:    "evt-1",
		EventName:  "telegram.message.received",
		Cursor:     "11",
		Text:       "hello dup",
	})
	if err != nil || newlyDup || itemDup.ID != "" {
		t.Fatalf("expected dup false, got item=%+v newly=%v err=%v", itemDup, newlyDup, err)
	}
	cur, err := s.GetEventCursor(ctx, "tg", "telegram.message.received")
	if err != nil || cur != "11" {
		t.Fatalf("expected cursor 11 after atomic enqueue, got %q err=%v", cur, err)
	}

	// 三种结局：办完、放弃、推迟。
	created, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "Submit PR #8", Detail: "refactor"})
	if err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}
	abandoned, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "Drop me"})
	if err != nil {
		t.Fatalf("CreateTodo 2: %v", err)
	}
	deferred, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "Later"})
	if err != nil {
		t.Fatalf("CreateTodo 3: %v", err)
	}
	if _, err := s.ResolveTodo(ctx, engine.TodoResolveInput{ID: item1.ID, Status: engine.TodoDone, Resolution: "replied"}); err != nil {
		t.Fatalf("ResolveTodo done: %v", err)
	}
	if _, err := s.ResolveTodo(ctx, engine.TodoResolveInput{ID: abandoned.ID, Status: engine.TodoAbandoned, Resolution: "wontdo"}); err != nil {
		t.Fatalf("ResolveTodo abandoned: %v", err)
	}
	if _, err := s.ResolveTodo(ctx, engine.TodoResolveInput{ID: deferred.ID, Status: engine.TodoDeferred, Resolution: "alarm-1"}); err != nil {
		t.Fatalf("ResolveTodo deferred: %v", err)
	}

	// 验证全量列出超过 50 条待办。
	for i := 0; i < 55; i++ {
		if _, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: fmt.Sprintf("bulk-%d", i)}); err != nil {
			t.Fatalf("bulk CreateTodo %d: %v", i, err)
		}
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
	pending, err := s2.ListTodos(ctx, engine.TodoPending)
	if err != nil || len(pending) != 56 {
		t.Fatalf("expected 56 pending todos restored without truncation, got %d err=%v", len(pending), err)
	}
	if _, err := s2.ResolveTodo(ctx, engine.TodoResolveInput{ID: created.ID, Status: engine.TodoDone, Resolution: "merged"}); err != nil {
		t.Fatalf("ResolveTodo created: %v", err)
	}
	if got, _ := s2.GetTodo(ctx, item1.ID); got.Status != engine.TodoDone {
		t.Fatalf("expected done persisted, got %+v", got)
	}
	if got, _ := s2.GetTodo(ctx, abandoned.ID); got.Status != engine.TodoAbandoned {
		t.Fatalf("expected abandoned persisted, got %+v", got)
	}
	if got, _ := s2.GetTodo(ctx, deferred.ID); got.Status != engine.TodoDeferred {
		t.Fatalf("expected deferred persisted, got %+v", got)
	}
	txt, err := s2.ReadMemory(ctx, "", []string{"AGENTS.md"})
	if err != nil || !strings.Contains(txt, "Always verify thoroughly.") || !strings.Contains(txt, "Rule 2: concise.") {
		t.Fatalf("unexpected memory content: %q err=%v", txt, err)
	}
	hits, err := s2.SearchMemory(ctx, "thoroughly", 5)
	if err != nil || len(hits) != 1 || hits[0].Name != "AGENTS.md" {
		t.Fatalf("unexpected memory search hits: %+v err=%v", hits, err)
	}
}
