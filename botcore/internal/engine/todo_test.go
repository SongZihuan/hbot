package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

func TestTodoServiceLifecycleAndTools(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	svc := newTodoService(st, nil)

	// 外部观察入队与幂等去重。
	item1, newly1, err := svc.enqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "hello",
	})
	if err != nil || !newly1 || item1.ID == "" || item1.Status != storecontract.TodoPending {
		t.Fatalf("enqueue 1: item=%+v newly=%v err=%v", item1, newly1, err)
	}
	if _, newlyDup, err := svc.enqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "dup",
	}); err != nil || newlyDup {
		t.Fatalf("expected duplicate ignored, newly=%v err=%v", newlyDup, err)
	}

	// 读取列表不会移出队列。
	res, err := svc.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: ToolTodoList})
	if err != nil || res.IsError || !strings.Contains(res.Content, item1.ID) {
		t.Fatalf("todo__list failed: %+v err=%v", res, err)
	}
	pending, err := svc.listPending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected pending item retained after list, got %+v err=%v", pending, err)
	}

	// 创建、更新并办完。
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c2", Name: ToolTodoCreate,
		Arguments: json.RawMessage(`{"title":"Draft reply","detail":"initial"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__create failed: %+v err=%v", res, err)
	}
	var created storecontract.TodoItem
	if err := json.Unmarshal([]byte(res.Content), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c3", Name: ToolTodoUpdate,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","detail":"updated"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "updated") {
		t.Fatalf("todo__update failed: %+v err=%v", res, err)
	}
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c4", Name: ToolTodoComplete,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","notes":"sent"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__complete failed: %+v err=%v", res, err)
	}

	// 放弃 item1。
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c5", Name: ToolTodoAbandon,
		Arguments: json.RawMessage(`{"id":"` + item1.ID + `","reason":"obsolete"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__abandon failed: %+v err=%v", res, err)
	}
	pending, _ = svc.listPending(ctx)
	if len(pending) != 0 {
		t.Fatalf("expected empty queue after complete & abandon, got %+v", pending)
	}
}

func TestTodoCompleteAndAbandonCancelLinkedCronsOnly(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	cronStore := newMemCronStore(st)
	cronMgr := newCronManager(cronStore, cronOptions{cancelTimeout: time.Minute, retryBackoff: 5 * time.Millisecond})
	svc := newTodoService(st, nil)
	coord := &todoCoordinatorToolset{todo: svc, cron: cronMgr, fgTimeout: time.Minute}

	tDone, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T1", Title: "done task"})
	tAbandon, _ := st.CreateTodo(ctx, storecontract.TodoCreateInput{ID: "T2", Title: "abandon task"})
	future := time.Now().UTC().Add(time.Hour)
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "defer-todo-T1", FireAt: future, Reason: "defer T1", TodoID: tDone.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "linked-T2", FireAt: future, Reason: "linked T2", TodoID: tAbandon.ID})
	_, _ = cronStore.ScheduleCron(ctx, storecontract.CronScheduleInput{ID: "independent", FireAt: future, Reason: "keep me"})

	res, _ := coord.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)})
	if res.IsError {
		t.Fatalf("todo__complete: %+v", res)
	}
	res, _ = coord.Call(ctx, llmcontract.ToolCall{ID: "c2", Name: ToolTodoAbandon, Arguments: json.RawMessage(`{"id":"T2","reason":"no longer needed"}`)})
	if res.IsError {
		t.Fatalf("todo__abandon: %+v", res)
	}
	pending, _ := cronStore.ListCrons(ctx, storecontract.CronPending)
	if len(pending) != 1 || pending[0].ID != "independent" {
		t.Fatalf("expected only independent cron pending, got %+v", pending)
	}
}
