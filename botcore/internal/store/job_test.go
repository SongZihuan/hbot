package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestStoreJobLifecycleAndInterruptIdempotency(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	s, err := Open("bot-job", dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	j1, err := s.CreateJob(ctx, engine.JobCreateInput{
		ToolCallID:        "c1",
		ToolName:          "op__long",
		Arguments:         `{"x":1}`,
		ForegroundTimeout: time.Second,
		BackgroundTimeout: 5 * time.Minute,
	})
	if err != nil || j1.ID != "J1" || j1.Status != engine.JobRunning {
		t.Fatalf("CreateJob J1: %+v err=%v", j1, err)
	}
	j2, err := s.CreateJob(ctx, engine.JobCreateInput{
		ToolCallID:        "c2",
		ToolName:          "op__stuck",
		ForegroundTimeout: 0,
		BackgroundTimeout: engine.BackgroundTimeoutUnlimited,
	})
	if err != nil || j2.ID != "J2" || j2.BackgroundTimeout != engine.BackgroundTimeoutUnlimited {
		t.Fatalf("CreateJob J2: %+v err=%v", j2, err)
	}

	notice := engine.JobTodoNotice{
		EventName: "job.completed",
		Title:     "background job J1 completed (op__long)",
		Detail:    json.RawMessage(`{"job_id":"J1","result":"ok"}`),
	}
	doneJ1, newly, err := s.CompleteJob(ctx, engine.JobCompleteInput{
		ID:     j1.ID,
		Status: engine.JobCompleted,
		Result: "ok",
		Todo:   &notice,
	})
	if err != nil || !newly || doneJ1.Status != engine.JobCompleted {
		t.Fatalf("CompleteJob J1: %+v newly=%v err=%v", doneJ1, newly, err)
	}
	// 幂等重复完成不得再次入队。
	_, newlyDup, err := s.CompleteJob(ctx, engine.JobCompleteInput{
		ID:     j1.ID,
		Status: engine.JobFailed,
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
	s2, err := Open("bot-job", dir)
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

	todos, err := s2.ListTodos(ctx, engine.TodoPending)
	if err != nil || len(todos) != 2 {
		t.Fatalf("expected 2 pending job todos (J1 completed + J2 interrupted), got %+v err=%v", todos, err)
	}
	if !strings.Contains(todos[1].Detail, "副作用不确定") {
		t.Fatalf("expected interrupted todo detail with uncertain side effects, got %+v", todos[1])
	}
}

func TestMigrateV4ToV5CreatesBackgroundJobsTable(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(dir, stateDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE todos (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			id TEXT NOT NULL UNIQUE,
			title TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			event_name TEXT NOT NULL DEFAULT '',
			event_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			resolution TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX idx_todos_dedup ON todos(source, event_id) WHERE event_id != ''`,
		`INSERT INTO todos (id, title, created_at, updated_at) VALUES ('T1', 'keep me', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`PRAGMA user_version=4`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	_ = db.Close()

	s, err := Open("bot-v4", dir)
	if err != nil {
		t.Fatalf("Open v4->v5: %v", err)
	}
	defer func() { _ = s.Close() }()

	if _, err := s.CreateJob(ctx, engine.JobCreateInput{
		ToolCallID:        "c1",
		ToolName:          "op__new",
		ForegroundTimeout: time.Second,
		BackgroundTimeout: time.Minute,
	}); err != nil {
		t.Fatalf("CreateJob after v4->v5 migration: %v", err)
	}
	todos, err := s.ListTodos(ctx, engine.TodoPending)
	if err != nil || len(todos) != 1 || todos[0].ID != "T1" {
		t.Fatalf("expected existing v4 todos preserved, got %+v err=%v", todos, err)
	}
}
