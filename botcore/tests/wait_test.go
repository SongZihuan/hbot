package tests_test

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	_ "modernc.org/sqlite"
)

// waitUntil 在超时前周期性检查 cond，一旦成立立即返回；超时后说明正在等待的条件并失败。
func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("等待超时（%s）：%s", timeout, desc)
}

// waitEnsureNotHappened 用于确认「某件事最终没有发生」的负向确认窗口。
//
// 仅适用于验证未重复唤醒、未误触发已取消定时、迟到结果未泄漏等负向场景；
// 等待正向状态就绪请使用 [waitUntil]。
func waitEnsureNotHappened(d time.Duration, reason string) {
	_ = reason
	time.Sleep(d)
}

// openReadOnlyStateDB 以 SQLite 只读 URI 打开 state.db，避免干扰正在运行的实例连接。
func openReadOnlyStateDB(dir string) (*sql.DB, error) {
	dbURI := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(filepath.Join(dir, "state.db")),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)",
	}).String()
	return sql.Open("sqlite", dbURI)
}

// waitTodoDone 在超时前只读轮询 state.db，等待指定 (source, event_id) 对应的待办进入 done 状态。
func waitTodoDone(t *testing.T, dir, source, eventID string, timeout time.Duration) {
	t.Helper()
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer func() { _ = db.Close() }()

	var lastStatus string
	var lastErr error
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var status string
		err := db.QueryRow(
			`SELECT status FROM todos WHERE source = ? AND event_id = ?`,
			source, eventID,
		).Scan(&status)
		if err == nil {
			if status == string(storecontract.TodoDone) {
				return
			}
			lastStatus = status
			lastErr = nil
		} else {
			lastErr = err
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("todo (%s, %s) did not reach done before %s (lastStatus=%q, lastErr=%v)",
		source, eventID, timeout, lastStatus, lastErr)
}

// waitCronStatus 在超时前只读轮询 state.db，等待指定 cron 条目达到目标状态。
func waitCronStatus(t *testing.T, dir, id, status string, timeout time.Duration) {
	t.Helper()
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer func() { _ = db.Close() }()

	waitUntil(t, timeout, "cron "+id+" reached status "+status, func() bool {
		var got string
		err := db.QueryRow(`SELECT status FROM cron_jobs WHERE id = ?`, id).Scan(&got)
		return err == nil && got == status
	})
}

// waitJobStatus 在超时前只读轮询 state.db，等待指定 tool_name 的后台任务达到目标状态。
func waitJobStatus(t *testing.T, dir, toolName, status string, timeout time.Duration) {
	t.Helper()
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer func() { _ = db.Close() }()

	waitUntil(t, timeout, "background job "+toolName+" reached status "+status, func() bool {
		var got string
		err := db.QueryRow(`SELECT status FROM background_jobs WHERE tool_name = ? ORDER BY seq DESC LIMIT 1`, toolName).Scan(&got)
		return err == nil && got == status
	})
}

// startBotInstance 创建并运行 [botcore.Instance]，等待 Ready 后返回幂等停机函数并在 t.Cleanup 中兜底释放。
func startBotInstance(t *testing.T, cfg botcore.Config, opts ...botcore.Option) func() error {
	t.Helper()
	inst, err := botcore.New(cfg, opts...)
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- inst.Serve(ctx)
	}()
	select {
	case <-inst.Ready():
	case err := <-errCh:
		cancel()
		t.Fatalf("inst.Serve exited before ready: %v", err)
	}

	var (
		stopOnce sync.Once
		closeErr error
	)
	stop := func() error {
		stopOnce.Do(func() {
			cancel()
			closeErr = <-errCh
		})
		return closeErr
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("inst.Serve: %v", err)
		}
	})
	return stop
}
