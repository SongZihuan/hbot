package store

import (
	"context"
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
	legacy := `{"next_seq":1,"items":{"T1":{"id":"T1","title":"旧任务","status":"doing"}}}`
	if err := os.WriteFile(filepath.Join(dir, "workboard.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open("bot-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.ListTodos(ctx, "all")
	if err != nil || len(items) != 1 || items[0].Title != "旧任务" {
		t.Fatalf("migration failed: %+v, %v", items, err)
	}
	if _, err := os.Stat(filepath.Join(dir, todoFileName)); err != nil {
		t.Fatalf("migrated file missing: %v", err)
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
	items, err = s.ListTodos(ctx, "all")
	if err != nil || len(items) != 2 {
		t.Fatalf("reopen lost todos: %+v, %v", items, err)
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
	items, err := s.ListTodos(ctx, "all")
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
