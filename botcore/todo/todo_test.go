package todo_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/todo"
)

type memTodoStore struct {
	mu    sync.Mutex
	next  int64
	items map[string]storecontract.TodoItem
	order []string
	dedup map[string]struct{}
}

func newMemTodoStore() *memTodoStore {
	return &memTodoStore{
		items: make(map[string]storecontract.TodoItem),
		dedup: make(map[string]struct{}),
	}
}

func (m *memTodoStore) nextIDLocked() string {
	for {
		m.next++
		id := fmt.Sprintf("T%d", m.next)
		if _, exists := m.items[id]; !exists {
			return id
		}
	}
}

func (m *memTodoStore) EnqueueObservation(_ context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if obs.EventID != "" {
		k := obs.EndpointID + ":" + obs.EventID
		if _, ok := m.dedup[k]; ok {
			return storecontract.TodoItem{}, false, nil
		}
		m.dedup[k] = struct{}{}
	}
	id := m.nextIDLocked()
	now := obs.Timestamp
	if now.IsZero() {
		now = time.Now().UTC()
	}
	item := storecontract.TodoItem{
		ID: id, Title: obs.Text, Detail: obs.Text,
		Source: obs.EndpointID, EventName: obs.EventName, EventID: obs.EventID,
		Status: storecontract.TodoPending, CreatedAt: now, UpdatedAt: now,
	}
	m.items[id] = item
	m.order = append(m.order, id)
	return item, true, nil
}

func (m *memTodoStore) CreateTodo(_ context.Context, in storecontract.TodoCreateInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(in.Title) == "" {
		return storecontract.TodoItem{}, errors.New("title is required")
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = m.nextIDLocked()
	}
	now := time.Now().UTC()
	item := storecontract.TodoItem{ID: id, Title: in.Title, Detail: in.Detail, Source: "self", Status: storecontract.TodoPending, CreatedAt: now, UpdatedAt: now}
	m.items[id] = item
	m.order = append(m.order, id)
	return item, nil
}

func (m *memTodoStore) UpdateTodo(_ context.Context, in storecontract.TodoUpdateInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[in.ID]
	if !ok {
		return storecontract.TodoItem{}, storecontract.ErrNotFound
	}
	if in.Title != nil {
		item.Title = *in.Title
	}
	if in.Detail != nil {
		item.Detail = *in.Detail
	}
	item.UpdatedAt = time.Now().UTC()
	m.items[in.ID] = item
	return item, nil
}

func (m *memTodoStore) ResolveTodo(_ context.Context, in storecontract.TodoResolveInput) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[in.ID]
	if !ok {
		return storecontract.TodoItem{}, storecontract.ErrNotFound
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending", in.ID)
	}
	item.Status = in.Status
	item.Resolution = in.Resolution
	item.UpdatedAt = time.Now().UTC()
	m.items[in.ID] = item
	return item, nil
}

func (m *memTodoStore) GetTodo(_ context.Context, id string) (storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[id]
	if !ok {
		return storecontract.TodoItem{}, storecontract.ErrNotFound
	}
	return item, nil
}

func (m *memTodoStore) ListTodos(_ context.Context, status storecontract.TodoStatus) ([]storecontract.TodoItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []storecontract.TodoItem
	for _, id := range m.order {
		it := m.items[id]
		if status == "" || it.Status == status {
			out = append(out, it)
		}
	}
	return out, nil
}

func TestTodoServiceLifecycleAndTools(t *testing.T) {
	ctx := context.Background()
	st := newMemTodoStore()
	svc := todo.New(st, nil)

	// 外部观察入队与幂等去重。
	item1, newly1, err := svc.EnqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "hello",
	})
	if err != nil || !newly1 || item1.ID == "" || item1.Status != storecontract.TodoPending {
		t.Fatalf("enqueue 1: item=%+v newly=%v err=%v", item1, newly1, err)
	}
	if _, newlyDup, err := svc.EnqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: "im", EventID: "e1", EventName: "msg.received", Text: "dup",
	}); err != nil || newlyDup {
		t.Fatalf("expected duplicate ignored, newly=%v err=%v", newlyDup, err)
	}

	// 读取列表不会移出队列。
	res, err := svc.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: todo.ToolList})
	if err != nil || res.IsError || !strings.Contains(res.Content, item1.ID) {
		t.Fatalf("todo__list failed: %+v err=%v", res, err)
	}
	pending, err := svc.ListPending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected pending item retained after list, got %+v err=%v", pending, err)
	}

	// 创建、更新并办完。
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c2", Name: todo.ToolCreate,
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
		ID: "c3", Name: todo.ToolUpdate,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","detail":"updated"}`),
	})
	if err != nil || res.IsError || !strings.Contains(res.Content, "updated") {
		t.Fatalf("todo__update failed: %+v err=%v", res, err)
	}
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c4", Name: todo.ToolComplete,
		Arguments: json.RawMessage(`{"id":"` + created.ID + `","notes":"sent"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__complete failed: %+v err=%v", res, err)
	}

	// 放弃 item1。
	res, err = svc.Call(ctx, llmcontract.ToolCall{
		ID: "c5", Name: todo.ToolAbandon,
		Arguments: json.RawMessage(`{"id":"` + item1.ID + `","reason":"obsolete"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("todo__abandon failed: %+v err=%v", res, err)
	}
	pending, _ = svc.ListPending(ctx)
	if len(pending) != 0 {
		t.Fatalf("expected empty queue after complete & abandon, got %+v", pending)
	}
}
