package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/store"
)

func TestStoreJobLifecycleAndInterruptIdempotency(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	s, err := store.Open("bot-job", dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	j1, err := s.CreateJob(ctx, storecontract.JobCreateInput{
		ToolCallID:        "c1",
		ToolName:          "op__long",
		Arguments:         `{"x":1}`,
		ForegroundTimeout: time.Second,
		BackgroundTimeout: 5 * time.Minute,
	})
	if err != nil || j1.ID != "J1" || j1.Status != storecontract.JobRunning {
		t.Fatalf("CreateJob J1: %+v err=%v", j1, err)
	}
	const backgroundTimeoutUnlimited time.Duration = -1
	j2, err := s.CreateJob(ctx, storecontract.JobCreateInput{
		ToolCallID:        "c2",
		ToolName:          "op__stuck",
		ForegroundTimeout: 0,
		BackgroundTimeout: backgroundTimeoutUnlimited,
	})
	if err != nil || j2.ID != "J2" || j2.BackgroundTimeout != backgroundTimeoutUnlimited {
		t.Fatalf("CreateJob J2: %+v err=%v", j2, err)
	}

	notice := storecontract.JobTodoNotice{
		EventName: "job.completed",
		Title:     "background job J1 completed (op__long)",
		Detail:    json.RawMessage(`{"job_id":"J1","result":"ok"}`),
	}
	doneJ1, newly, err := s.CompleteJob(ctx, storecontract.JobCompleteInput{
		ID:     j1.ID,
		Status: storecontract.JobCompleted,
		Result: "ok",
		Todo:   &notice,
	})
	if err != nil || !newly || doneJ1.Status != storecontract.JobCompleted {
		t.Fatalf("CompleteJob J1: %+v newly=%v err=%v", doneJ1, newly, err)
	}
	// 幂等重复完成不得再次入队。
	_, newlyDup, err := s.CompleteJob(ctx, storecontract.JobCompleteInput{
		ID:     j1.ID,
		Status: storecontract.JobFailed,
		Result: "dup",
		Todo:   &notice,
	})
	if err != nil || newlyDup {
		t.Fatalf("expected duplicate CompleteJob ignored, newly=%v err=%v", newlyDup, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// 重启后仅 J2 残留 running，应原子标记为 interrupted 并写入待办队列。
	s2, err := store.Open("bot-job", dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()

	interrupted, count, err := s2.InterruptRunningJobs(ctx, time.Now().UTC())
	if err != nil || len(interrupted) != 1 || count != 1 || interrupted[0].ID != "J2" {
		t.Fatalf("InterruptRunningJobs 1: %+v count=%d err=%v", interrupted, count, err)
	}
	if !strings.Contains(interrupted[0].Result, "副作用不确定") {
		t.Fatalf("expected uncertain side effects text, got %+v", interrupted[0])
	}

	// 二次重启不重复产生中断事件。
	interrupted2, count2, err := s2.InterruptRunningJobs(ctx, time.Now().UTC())
	if err != nil || len(interrupted2) != 0 || count2 != 0 {
		t.Fatalf("InterruptRunningJobs 2: %+v count=%d err=%v", interrupted2, count2, err)
	}

	todos, err := s2.ListTodos(ctx, storecontract.TodoPending)
	if err != nil || len(todos) != 2 {
		t.Fatalf("expected 2 pending job todos (J1 completed + J2 interrupted), got %+v err=%v", todos, err)
	}
	if !strings.Contains(todos[1].Detail, "副作用不确定") {
		t.Fatalf("expected interrupted todo detail with uncertain side effects, got %+v", todos[1])
	}
}
