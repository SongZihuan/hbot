package store_test

import (
	"context"
	"testing"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/store"
)

func TestCreateTodoDoesNotOverwrite(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open("bot-1", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "指定任务"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.CreateTodo(ctx, storecontract.TodoCreateInput{Title: "自动任务"})
	if err != nil || got.ID != "T3" {
		t.Fatalf("generated id collision: %+v, %v", got, err)
	}
	if _, err := s.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "重复任务"}); err == nil {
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
