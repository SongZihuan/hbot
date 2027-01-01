package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
	"github.com/SongZihuan/hbot/botcore/todo"
)

func TestTodoCompleteAndAbandonCancelLinkedCronsOnly(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	cronStore := cron.NewMemStore(st)
	cronMgr := cron.New(cronStore, cron.Options{CancelTimeout: time.Minute, RetryBackoff: 5 * time.Millisecond})
	svc := todo.New(st, nil)
	coord := &todoCoordinatorToolset{todo: svc, cron: cronMgr, fgTimeout: time.Minute}

	tDone, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "done task"})
	tAbandon, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "abandon task"})
	future := time.Now().UTC().Add(time.Hour)
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "defer-todo-T1", FireAt: future, Reason: "defer T1", TodoID: tDone.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "linked-T2", FireAt: future, Reason: "linked T2", TodoID: tAbandon.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "independent", FireAt: future, Reason: "keep me"})

	res, _ := coord.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: todo.ToolComplete, Arguments: json.RawMessage(`{"id":"T1"}`)})
	if res.IsError {
		t.Fatalf("todo__complete: %+v", res)
	}
	res, _ = coord.Call(ctx, llmcontract.ToolCall{ID: "c2", Name: todo.ToolAbandon, Arguments: json.RawMessage(`{"id":"T2","reason":"no longer needed"}`)})
	if res.IsError {
		t.Fatalf("todo__abandon: %+v", res)
	}
	pending, _ := cronStore.ListCrons(ctx, storecontract.CronPending)
	if len(pending) != 1 || pending[0].ID != "independent" {
		t.Fatalf("expected only independent cron pending, got %+v", pending)
	}
}
