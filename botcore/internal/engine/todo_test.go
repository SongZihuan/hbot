package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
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

type failingCronStore struct {
	*memCronStore
	schedErr  error
	cancelErr error
	cancelled bool
}

func (f *failingCronStore) ScheduleCron(ctx context.Context, in CronScheduleInput) (CronEntry, error) {
	if f.schedErr != nil {
		return CronEntry{}, f.schedErr
	}
	return f.memCronStore.ScheduleCron(ctx, in)
}

func (f *failingCronStore) CancelCron(ctx context.Context, id string) (bool, error) {
	if f.cancelErr != nil {
		return false, f.cancelErr
	}
	ok, err := f.memCronStore.CancelCron(ctx, id)
	if ok {
		f.cancelled = true
	}
	return ok, err
}

type failingResolveTodoStore struct {
	*memStore
	resolveErr error
}

func (f *failingResolveTodoStore) ResolveTodo(ctx context.Context, in TodoResolveInput) (TodoItem, error) {
	if f.resolveErr != nil && in.Status == TodoDeferred {
		return TodoItem{}, f.resolveErr
	}
	return f.memStore.ResolveTodo(ctx, in)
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
	baseCron := newMemCronStore(st)
	fc := &failingCronStore{memCronStore: baseCron}
	cronMgr := newCronManager(fc, time.Minute, 5*time.Millisecond, nil)
	svc.setCron(cronMgr)
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d2", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `"}`),
	})
	if !res.IsError {
		t.Fatalf("expected error when after/at missing, got %+v", res)
	}

	// 调度器失败时报错并保留 pending。
	fc.schedErr = errors.New("cron offline")
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d3", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"10m"}`),
	})
	if !res.IsError || !strings.Contains(res.Content, "cron offline") {
		t.Fatalf("expected scheduler failure, got %+v", res)
	}
	if got, _ := st.GetTodo(ctx, item.ID); got.Status != TodoPending {
		t.Fatalf("expected todo to remain pending after scheduler error, got %+v", got)
	}
	fc.schedErr = nil

	// 调度成功但 ResolveTodo 失败且撤回成功时，提示已撤回并保留 pending。
	failStore := &failingResolveTodoStore{memStore: st, resolveErr: errors.New("disk full")}
	svcFail := newTodoService(failStore, nil)
	svcFail.setCron(cronMgr)
	res, _ = svcFail.Call(ctx, ToolCall{
		ID: "d3b", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"15m","reason":"retry"}`),
	})
	if !res.IsError || !strings.Contains(res.Content, "scheduled wakeup cancelled") || !fc.cancelled {
		t.Fatalf("expected cancelled hint when rollback succeeds, got %+v cancelled=%v", res, fc.cancelled)
	}

	// 调度成功但 ResolveTodo 失败且撤回也失败时，提示无法确认撤回并保留 pending。
	fc.cancelErr = errors.New("cancel failed")
	res, _ = svcFail.Call(ctx, ToolCall{
		ID: "d3c", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"15m","reason":"retry"}`),
	})
	if !res.IsError || !strings.Contains(res.Content, "could not be confirmed cancelled") {
		t.Fatalf("expected unconfirmed cancel hint, got %+v", res)
	}
	fc.cancelErr = nil

	// 调度成功后才标记为 deferred，并绑定 TodoID。
	res, _ = svc.Call(ctx, ToolCall{
		ID: "d4", Name: ToolTodoDefer,
		Arguments: json.RawMessage(`{"id":"` + item.ID + `","after":"15m","reason":"follow up"}`),
	})
	if res.IsError {
		t.Fatalf("expected defer success, got %+v", res)
	}
	got, _ := st.GetTodo(ctx, item.ID)
	if got.Status != TodoDeferred || !strings.Contains(got.Resolution, deferCronID(item.ID)) {
		t.Fatalf("expected deferred todo with cron resolution, got %+v", got)
	}
	pending, _ := baseCron.ListCrons(ctx, CronPending)
	if len(pending) != 1 || pending[0].ID != deferCronID(item.ID) || pending[0].TodoID != item.ID {
		t.Fatalf("expected pending linked cron, got %+v", pending)
	}
}

func TestTodoCompleteAndAbandonCancelLinkedCronsOnly(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	cronStore := newMemCronStore(st)
	cronMgr := newCronManager(cronStore, time.Minute, 5*time.Millisecond, nil)
	svc := newTodoService(st, nil)
	svc.setCron(cronMgr)

	tDone, _ := st.CreateTodo(ctx, TodoCreateInput{ID: "T1", Title: "done task"})
	tAbandon, _ := st.CreateTodo(ctx, TodoCreateInput{ID: "T2", Title: "abandon task"})
	future := time.Now().UTC().Add(time.Hour)
	_, _ = cronStore.ScheduleCron(ctx, CronScheduleInput{ID: "defer-todo-T1", FireAt: future, Reason: "defer T1", TodoID: tDone.ID})
	_, _ = cronStore.ScheduleCron(ctx, CronScheduleInput{ID: "linked-T2", FireAt: future, Reason: "linked T2", TodoID: tAbandon.ID})
	_, _ = cronStore.ScheduleCron(ctx, CronScheduleInput{ID: "independent", FireAt: future, Reason: "keep me"})

	res, _ := svc.Call(ctx, ToolCall{ID: "c1", Name: ToolTodoComplete, Arguments: json.RawMessage(`{"id":"T1"}`)})
	if res.IsError {
		t.Fatalf("todo__complete: %+v", res)
	}
	res, _ = svc.Call(ctx, ToolCall{ID: "c2", Name: ToolTodoAbandon, Arguments: json.RawMessage(`{"id":"T2","reason":"no longer needed"}`)})
	if res.IsError {
		t.Fatalf("todo__abandon: %+v", res)
	}
	pending, _ := cronStore.ListCrons(ctx, CronPending)
	if len(pending) != 1 || pending[0].ID != "independent" {
		t.Fatalf("expected only independent cron pending, got %+v", pending)
	}
}
