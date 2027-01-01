package cron_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
)

func TestCronToolsValidationAndLifecycle(t *testing.T) {
	ctx := context.Background()
	cronStore := cron.NewMemStore(nil)
	mgr := cron.New(cronStore, cron.Options{CancelTimeout: time.Minute, RetryBackoff: 5 * time.Millisecond})

	// cron__now 返回合法 RFC3339 与星期。
	nowRes, err := mgr.Call(ctx, llmcontract.ToolCall{ID: "n1", Name: cron.ToolNow})
	if err != nil || nowRes.IsError || !strings.Contains(nowRes.Content, "(") {
		t.Fatalf("cron__now unexpected: %+v err=%v", nowRes, err)
	}

	// 非法参数：缺 after/at、同时传 after/at、负时长、非法 RFC3339。
	badArgs := []string{
		`{"reason":"missing time"}`,
		`{"after":"5m","at":"2030-01-01T00:00:00Z"}`,
		`{"after":"-1s"}`,
		`{"at":"not-a-time"}`,
	}
	for i, raw := range badArgs {
		res, _ := mgr.Call(ctx, llmcontract.ToolCall{ID: "bad", Name: cron.ToolSchedule, Arguments: json.RawMessage(raw)})
		if !res.IsError {
			t.Fatalf("case %d (%s): expected error, got %+v", i, raw, res)
		}
	}

	// 正常调度、覆盖同 ID pending、列表查询与取消。
	res, _ := mgr.Call(ctx, llmcontract.ToolCall{
		ID: "s1", Name: cron.ToolSchedule,
		Arguments: json.RawMessage(`{"id":"job-1","after":"1h","reason":"first"}`),
	})
	if res.IsError {
		t.Fatalf("schedule s1: %+v", res)
	}
	res, _ = mgr.Call(ctx, llmcontract.ToolCall{
		ID: "s2", Name: cron.ToolSchedule,
		Arguments: json.RawMessage(`{"id":"job-1","after":"2h","reason":"updated","payload":"{\"k\":1}"}`),
	})
	if res.IsError || !strings.Contains(res.Content, "updated") {
		t.Fatalf("schedule overwrite s2: %+v", res)
	}
	listRes, _ := mgr.Call(ctx, llmcontract.ToolCall{ID: "l1", Name: cron.ToolList})
	if listRes.IsError || !strings.Contains(listRes.Content, "job-1") || !strings.Contains(listRes.Content, "updated") {
		t.Fatalf("cron__list: %+v", listRes)
	}
	var listed []storecontract.CronEntry
	if err := json.Unmarshal([]byte(listRes.Content), &listed); err != nil || len(listed) != 1 {
		t.Fatalf("expected 1 pending entry, got %+v err=%v", listed, err)
	}

	// 取消后不再处于 pending，重复取消报错。
	cancelRes, _ := mgr.Call(ctx, llmcontract.ToolCall{ID: "c1", Name: cron.ToolCancel, Arguments: json.RawMessage(`{"id":"job-1"}`)})
	if cancelRes.IsError {
		t.Fatalf("cron__cancel: %+v", cancelRes)
	}
	cancelAgain, _ := mgr.Call(ctx, llmcontract.ToolCall{ID: "c2", Name: cron.ToolCancel, Arguments: json.RawMessage(`{"id":"job-1"}`)})
	if !cancelAgain.IsError {
		t.Fatalf("expected error cancelling non-pending cron, got %+v", cancelAgain)
	}
	fireRes, err := cronStore.FireDueCrons(ctx, time.Now().UTC().Add(3*time.Hour))
	if err != nil || len(fireRes.Fired) != 0 || fireRes.NewlyNotified != 0 {
		t.Fatalf("cancelled cron must not fire: %+v err=%v", fireRes, err)
	}
}

type stubTodoStore struct {
	storecontract.TodoStore
	mu   sync.Mutex
	seen map[string]bool
}

func (s *stubTodoStore) EnqueueObservation(_ context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	key := obs.EndpointID + "\x00" + obs.EventID
	if s.seen[key] {
		return storecontract.TodoItem{}, false, nil
	}
	s.seen[key] = true
	return storecontract.TodoItem{ID: "T1", Source: obs.EndpointID, EventID: obs.EventID, Title: obs.Text}, true, nil
}

func TestCronRunInvokesWakeCallbackOnFire(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wakes atomic.Int32
	cronStore := cron.NewMemStore(&stubTodoStore{})
	mgr := cron.New(cronStore, cron.Options{
		CancelTimeout: time.Minute,
		RetryBackoff:  5 * time.Millisecond,
		Wake:          func() { wakes.Add(1) },
	})
	if _, err := mgr.Schedule(ctx, storecontract.CronScheduleInput{
		ID:     "due-1",
		FireAt: time.Now().UTC().Add(-time.Second),
		Reason: "fire now",
	}); err != nil {
		t.Fatalf("schedule due cron: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && wakes.Load() < 1 {
		time.Sleep(5 * time.Millisecond)
	}
	if wakes.Load() != 1 {
		cancel()
		<-done
		t.Fatalf("expected wake callback called once, got %d", wakes.Load())
	}
	cancel()
	<-done

	if wakes.Load() != 1 {
		t.Fatalf("expected wake callback called once after exit, got %d", wakes.Load())
	}
	fired, err := cronStore.ListCrons(context.Background(), storecontract.CronFired)
	if err != nil || len(fired) != 1 || fired[0].ID != "due-1" {
		t.Fatalf("expected due-1 fired, got %+v err=%v", fired, err)
	}
}
