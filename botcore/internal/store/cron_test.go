package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

func TestCronStorePersistenceOrderingAndIdempotentFire(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open("bot-cron", dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	base := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	// 故意混合整秒与亚秒精度，验证 SQLite 文本比较不因 'Z' > '.' 而乱序。
	eSub, err := s.ScheduleCron(ctx, engine.CronScheduleInput{
		ID:     "subsec",
		FireAt: base.Add(500 * time.Millisecond),
		Reason: "subsecond",
	})
	if err != nil {
		t.Fatalf("ScheduleCron subsec: %v", err)
	}
	eWhole, err := s.ScheduleCron(ctx, engine.CronScheduleInput{
		ID:     "whole",
		FireAt: base.Add(time.Second),
		Reason: "whole-second",
	})
	if err != nil {
		t.Fatalf("ScheduleCron whole: %v", err)
	}
	if _, err := s.ScheduleCron(ctx, engine.CronScheduleInput{
		ID:     "cancelled",
		FireAt: base,
		Reason: "skip",
	}); err != nil {
		t.Fatalf("ScheduleCron cancelled: %v", err)
	}
	ok, err := s.CancelCron(ctx, "cancelled")
	if err != nil || !ok {
		t.Fatalf("CancelCron: ok=%v err=%v", ok, err)
	}

	// 重开数据库确认持久化不丢失且排序正确。
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open("bot-cron", dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = s.Close() }()

	pending, err := s.ListCrons(ctx, engine.CronPending)
	if err != nil || len(pending) != 2 {
		t.Fatalf("expected 2 pending crons after reopen, got %+v err=%v", pending, err)
	}
	if pending[0].ID != eSub.ID || pending[1].ID != eWhole.ID {
		t.Fatalf("unexpected ordering: %+v", pending)
	}

	// 触发到 base+1s，应同时触发 subsec 与 whole 且顺序正确；再次触发幂等无新增。
	fireRes, err := s.FireDueCrons(ctx, base.Add(time.Second))
	if err != nil || len(fireRes.Fired) != 2 || fireRes.NewlyNotified != 2 {
		t.Fatalf("FireDueCrons 1: %+v err=%v", fireRes, err)
	}
	if fireRes.Fired[0].ID != "subsec" || fireRes.Fired[1].ID != "whole" {
		t.Fatalf("unexpected fired order: %+v", fireRes.Fired)
	}
	fireRes2, err := s.FireDueCrons(ctx, base.Add(2*time.Second))
	if err != nil || len(fireRes2.Fired) != 0 || fireRes2.NewlyNotified != 0 {
		t.Fatalf("FireDueCrons 2 must be idempotent: %+v err=%v", fireRes2, err)
	}

	// 同一逻辑 ID 触发后重新调度应拥有新 Seq，并能产生新的待办。
	reSched, err := s.ScheduleCron(ctx, engine.CronScheduleInput{
		ID:     "whole",
		FireAt: base.Add(2 * time.Second),
		Reason: "whole-again",
	})
	if err != nil || reSched.Seq <= eWhole.Seq {
		t.Fatalf("reschedule whole: %+v err=%v", reSched, err)
	}
	fireRes3, err := s.FireDueCrons(ctx, base.Add(2*time.Second))
	if err != nil || fireRes3.NewlyNotified != 1 {
		t.Fatalf("expected rescheduled entry to produce 1 new todo: %+v err=%v", fireRes3, err)
	}
	todos, err := s.ListTodos(ctx, engine.TodoPending)
	if err != nil || len(todos) != 3 {
		t.Fatalf("expected 3 pending cron todos total, got %+v err=%v", todos, err)
	}
}

func TestMigrateLegacyClockJSONFromV5(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, stateDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 构造 v5 表结构与已消费 cursor=1。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := createSchemaTablesTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_cursors (endpoint_id, event_name, cursor, updated_at) VALUES ('clock', 'clock.wakeup', '1', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version=5`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	clockJSON := map[string]any{
		"next_event_seq": 3,
		"next_alarm_seq": 4,
		"alarms": map[string]any{
			"defer-todo-T9": map[string]any{
				"id":      "defer-todo-T9",
				"fire_at": "2028-01-01T00:00:00Z",
				"reason":  "deferred wakeup",
				"payload": map[string]any{"deferred_todo_id": "T9"},
			},
			"overdue": map[string]any{
				"id":      "overdue",
				"fire_at": "2020-01-01T00:00:00Z",
				"reason":  "missed alarm",
			},
		},
		"fired_events": []map[string]any{
			{
				"eventId":   "clock-1-old",
				"eventName": "clock.wakeup",
				"cursor":    "1",
				"timestamp": "2026-01-01T00:00:00Z",
				"data":      map[string]any{"text": "already consumed"},
			},
			{
				"eventId":   "clock-2-unconsumed",
				"eventName": "clock.wakeup",
				"cursor":    "2",
				"timestamp": "2026-01-01T00:05:00Z",
				"data":      map[string]any{"text": "unconsumed alarm"},
			},
		},
	}
	raw, _ := json.MarshalIndent(clockJSON, "", "  ")
	clockPath := filepath.Join(dir, legacyClockFileName)
	if err := os.WriteFile(clockPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open("bot-mig", dir)
	if err != nil {
		t.Fatalf("Open v5->v6: %v", err)
	}
	crons, err := s.ListCrons(ctx, engine.CronPending)
	if err != nil || len(crons) != 2 {
		t.Fatalf("expected 2 migrated pending crons, got %+v err=%v", crons, err)
	}
	if crons[0].ID != "overdue" || crons[1].ID != "defer-todo-T9" || crons[1].TodoID != "T9" {
		t.Fatalf("unexpected migrated crons: %+v", crons)
	}

	todos, err := s.ListTodos(ctx, engine.TodoPending)
	if err != nil || len(todos) != 1 || todos[0].EventID != "clock-2-unconsumed" || !strings.Contains(todos[0].Title, "unconsumed alarm") {
		t.Fatalf("expected only unconsumed clock event migrated, got %+v err=%v", todos, err)
	}
	cur, err := s.GetEventCursor(ctx, "clock", "clock.wakeup")
	if err != nil || cur != "2" {
		t.Fatalf("expected clock cursor advanced to 2, got %q err=%v", cur, err)
	}
	// 原 clock.json 文件保留作备份。
	if _, err := os.Stat(clockPath); err != nil {
		t.Fatalf("expected legacy clock.json kept as backup: %v", err)
	}
	_ = s.Close()

	// 二次打开不得重复迁移。
	s2, err := Open("bot-mig", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	crons2, _ := s2.ListCrons(ctx, engine.CronPending)
	todos2, _ := s2.ListTodos(ctx, "")
	if len(crons2) != 2 || len(todos2) != 1 {
		t.Fatalf("expected idempotent reopen, crons=%d todos=%d", len(crons2), len(todos2))
	}
}
