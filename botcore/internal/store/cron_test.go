package store

import (
	"context"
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
