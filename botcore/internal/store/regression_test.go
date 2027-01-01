package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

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
