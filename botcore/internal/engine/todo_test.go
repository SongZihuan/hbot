package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTodoServiceLifecycleAndTools(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	svc := newTodoService(st, nil)

	// 外部观察入队与幂等去重。
	item1, newly1, err := svc.enqueueObservation(ctx, Observation{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "hello",
	})
	if err != nil || !newly1 || item1.ID == "" || item1.Status != TodoPending {
		t.Fatalf("enqueue 1: item=%+v newly=%v err=%v", item1, newly1, err)
	}
	if _, newlyDup, err := svc.enqueueObservation(ctx, Observation{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "dup",
	}); err != nil || newlyDup {
		t.Fatalf("expected duplicate ignored, newly=%v err=%v", newlyDup, err)
	}

	// 读取列表不会移出队列。
	res, err := svc.Call(ctx, ToolCall{ID: "c1", Name: ToolTodoList})
	if err != nil || res.IsError || !strings.Contains(res.Content, item1.ID) {
		t.Fatalf("todo__list failed: %+v err=%v", res, err)
	}
	pending, err := svc.listPending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected pending item retained after list, got %+v err=%v", pending, err)
	}

	// 创建、更新并办完。
	res, err = svc.Call(ctx, ToolCall{
		ID: "c2", Name: ToolTodoCreate,
		Arguments: json.RawMessage(`{"title":"Draft reply","detail":"initial"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__create failed: %+v err=%v", res, err)
	}
	var created TodoItem
	if err := json.Unmarshal([]byte(res.Content), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	res, err = svc.Call(ctx, ToolCall{
		ID: "c3", Name: ToolTodoUpdate,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","detail":"updated"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "updated") {
		t.Fatalf("todo__update failed: %+v err=%v", res, err)
	}
	res, err = svc.Call(ctx, ToolCall{
		ID: "c4", Name: ToolTodoComplete,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","notes":"sent"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__complete failed: %+v err=%v", res, err)
	}

	// 放弃 item1。
	res, err = svc.Call(ctx, ToolCall{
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

func TestTodoDeferSafety(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	svc := newTodoService(st, nil)
	item, err := st.CreateTodo(ctx, TodoCreateInput{Title: "Check deploy later"})
	if err != nil {
		t.Fatalf("CreateTodo: %v", err)
	}

	// 未配置调度器时必须报错并保留 pending。
	res, _ := svc.Call(ctx, ToolCall{
		ID: "d1", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"30m","reason":"wait ci"}`),
	})
	if !res.IsError {
		t.Fatalf("expected error when scheduler unavailable, got %+v", res)
	}
	if got, _ := st.GetTodo(ctx, item.ID); got.Status != TodoPending {
		t.Fatalf("expected todo to remain pending, got %+v", got)
	}

	// 缺少 after 与 at 时报错并保留 pending。
	svc.setDeferScheduler(func(_ context.Context, _ deferScheduleInput) (string, error) {
		return "alarm-1", nil
	}, nil)
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d2", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
	})
	if !res.IsError {
		t.Fatalf("expected error when after/at missing, got %+v", res)
	}

	// 调度器失败时报错并保留 pending。
	svc.setDeferScheduler(func(_ context.Context, _ deferScheduleInput) (string, error) {
		return "", errors.New("clock offline")
	}, nil)
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d3", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"10m"}`),
	})
	if !res.IsError || !strings.Contains(res.Content, "clock offline") {
		t.Fatalf("expected scheduler failure, got %+v", res)
	}
	if got, _ := st.GetTodo(ctx, item.ID); got.Status != TodoPending {
		t.Fatalf("expected todo to remain pending after scheduler error, got %+v", got)
	}

	// 调度成功后才标记为 deferred。
	var captured deferScheduleInput
	svc.setDeferScheduler(func(_ context.Context, in deferScheduleInput) (string, error) {
		captured = in
		return `{"id":"alarm-42"}`, nil
	}, nil)
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d4", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"15m","reason":"follow up"}`),
	})
	if res.IsError {
		t.Fatalf("expected defer success, got %+v", res)
	}
	if captured.Todo.ID != item.ID || captured.After != "15m" || captured.Reason != "follow up" {
		t.Fatalf("unexpected scheduler input: %+v", captured)
	}
	got, _ := st.GetTodo(ctx, item.ID)
	if got.Status != TodoDeferred || !strings.Contains(got.Resolution, "alarm-42") {
		t.Fatalf("expected deferred todo with resolution, got %+v", got)
	}
}
