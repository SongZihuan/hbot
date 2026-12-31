package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestLoadLegacyWorkboard(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	legacy := `{"next_seq":1,"items":{"T1":{"id":"T1","title":"旧任务","status":"doing","waiting_for":"review","notify_target":"tg:1"}}}`
	if err := os.WriteFile(filepath.Join(dir, "workboard.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open("bot-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.ListTodos(ctx, "")
	if err != nil || len(items) != 1 || items[0].Title != "旧任务" || items[0].Status != engine.TodoPending {
		t.Fatalf("migration failed: %+v, %v", items, err)
	}
	if !strings.Contains(items[0].Detail, "waiting_for: review") || !strings.Contains(items[0].Detail, "notify_target: tg:1") {
		t.Fatalf("expected legacy fields preserved in detail, got %+v", items[0])
	}
	next, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "新任务"})
	if err != nil || next.ID != "T2" {
		t.Fatalf("unexpected next todo: %+v, %v", next, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open("bot-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	items, err = s.ListTodos(ctx, "")
	if err != nil || len(items) != 2 {
		t.Fatalf("reopen lost or duplicated todos: %+v, %v", items, err)
	}
}

func TestMigrateLegacyV3InboxAndTodoJSON(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	dbPath := filepath.Join(dir, stateDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyStmts := []string{
		`CREATE TABLE inbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			endpoint_id TEXT NOT NULL,
			event_id TEXT NOT NULL DEFAULT '',
			event_name TEXT NOT NULL DEFAULT '',
			cursor TEXT NOT NULL DEFAULT '',
			text TEXT NOT NULL DEFAULT '',
			raw_data TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'unread',
			policy TEXT NOT NULL DEFAULT '',
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			event_time TEXT NOT NULL,
			received_at TEXT NOT NULL
		)`,
		`INSERT INTO inbox (id, endpoint_id, event_id, event_name, text, raw_data, status, last_error, event_time, received_at) VALUES
			(1, 'tg', 'e-unread', 'msg', 'unread msg', '{"text":"unread msg"}', 'unread', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:01Z'),
			(2, 'tg', 'e-read', 'msg', 'read msg', '', 'read', '', '2026-01-01T00:00:02Z', '2026-01-01T00:00:03Z'),
			(3, 'tg', 'e-dead', 'msg', 'dead msg', '', 'dead', 'boom', '2026-01-01T00:00:04Z', '2026-01-01T00:00:05Z')`,
		`PRAGMA user_version=3`,
	}
	for _, stmt := range legacyStmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	_ = db.Close()

	todoJSON := `{"next_seq":2,"items":{"T1":{"id":"T1","title":"doing task","status":"doing","notes":"keep"},"T2":{"id":"T2","title":"done task","status":"done"}}}`
	if err := os.WriteFile(filepath.Join(dir, "todo.json"), []byte(todoJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open("bot-1", dir)
	if err != nil {
		t.Fatalf("Open v3->v4: %v", err)
	}
	all, err := s.ListTodos(ctx, "")
	if err != nil || len(all) != 5 {
		t.Fatalf("expected 5 migrated todos, got %+v err=%v", all, err)
	}
	if i1, _ := s.GetTodo(ctx, "I1"); i1.Status != engine.TodoPending {
		t.Fatalf("expected unread inbox migrated as pending, got %+v", i1)
	}
	if i2, _ := s.GetTodo(ctx, "I2"); i2.Status != engine.TodoDone {
		t.Fatalf("expected read inbox migrated as done, got %+v", i2)
	}
	if i3, _ := s.GetTodo(ctx, "I3"); i3.Status != engine.TodoAbandoned || i3.Resolution != "boom" {
		t.Fatalf("expected dead inbox migrated as abandoned with error, got %+v", i3)
	}
	if t1, _ := s.GetTodo(ctx, "T1"); t1.Status != engine.TodoPending || !strings.Contains(t1.Detail, "keep") {
		t.Fatalf("expected doing todo migrated as pending, got %+v", t1)
	}
	if t2, _ := s.GetTodo(ctx, "T2"); t2.Status != engine.TodoDone {
		t.Fatalf("expected done todo migrated as done, got %+v", t2)
	}

	// 验证迁移后的旧已读事件重放仍然去重。
	if _, newly, err := s.EnqueueObservation(ctx, engine.Observation{
		EndpointID: "tg", EventID: "e-read", EventName: "msg", Text: "replayed",
	}); err != nil || newly {
		t.Fatalf("expected migrated event deduped, newly=%v err=%v", newly, err)
	}
	_ = s.Close()

	// 二次打开不重复导入。
	s2, err := Open("bot-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	all2, err := s2.ListTodos(ctx, "")
	if err != nil || len(all2) != 5 {
		t.Fatalf("expected no duplicate migration on reopen, got %d err=%v", len(all2), err)
	}
}

func TestCreateTodoDoesNotOverwrite(t *testing.T) {
	ctx := context.Background()
	s, err := Open("bot-1", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateTodo(ctx, engine.TodoCreateInput{ID: "T2", Title: "指定任务"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.CreateTodo(ctx, engine.TodoCreateInput{Title: "自动任务"})
	if err != nil || got.ID != "T3" {
		t.Fatalf("generated id collision: %+v, %v", got, err)
	}
	if _, err := s.CreateTodo(ctx, engine.TodoCreateInput{ID: "T2", Title: "重复任务"}); err == nil {
		t.Fatal("expected duplicate id error")
	}
	items, err := s.ListTodos(ctx, "")
	if err != nil || len(items) != 2 {
		t.Fatalf("unexpected todos: %+v, %v", items, err)
	}
	for _, item := range items {
		if item.ID == "T2" && item.Title != "指定任务" {
			t.Fatalf("existing todo overwritten: %+v", item)
		}
	}
}

func TestConcurrentMemoryAppend(t *testing.T) {
	ctx := context.Background()
	s, err := Open("bot-1", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.AppendMemory(ctx, "log", fmt.Sprintf("[entry-%02d]", i))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ReadMemory(ctx, "log", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if !strings.Contains(got, fmt.Sprintf("[entry-%02d]", i)) {
			t.Fatalf("missing entry %d: %s", i, got)
		}
	}
}
