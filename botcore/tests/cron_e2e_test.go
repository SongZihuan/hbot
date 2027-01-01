package tests_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
)

func TestBotCoreE2ECronScheduleDeferWakeAndRestart(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	workMock.push("evt-defer", "task.event", "1", "please defer and schedule")

	var mu sync.Mutex
	var step int
	var scheduled bool
	var deferredOrigID string
	deferredTodoIDs := make(map[string]struct{})
	customTodoIDs := make(map[string]struct{})
	var cancelledFired bool

	srv := newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		var tcs []map[string]any
		if !scheduled && strings.Contains(last.Content, "please defer and schedule") && len(ids) > 0 {
			scheduled = true
			deferredOrigID = ids[0]
			deferArgs, _ := json.Marshal(map[string]string{"id": ids[0], "after": "350ms", "reason": "deferred-after-restart"})
			tcs = []map[string]any{
				toolCallParam("d1", "todo__defer", string(deferArgs)),
				toolCallParam("c1", "cron__schedule", `{"id":"keep-cron","after":"350ms","reason":"custom-cron-wakeup"}`),
				toolCallParam("c2", "cron__schedule", `{"id":"drop-cron","after":"300ms","reason":"should-cancel"}`),
				toolCallParam("c3", "cron__cancel", `{"id":"drop-cron"}`),
			}
		} else {
			// 按待办 ID 去重统计：两枚定时相近到期时，后触发的定时可能按突发思考规则打断
			// 前一条唤醒待办的 todo__complete，使其合法保留为 pending 并在下一轮重现提醒。
			for _, id := range ids {
				block := e2eTodoBlock(last.Content, id)
				if strings.Contains(block, "deferred-after-restart") {
					deferredTodoIDs[id] = struct{}{}
				}
				if strings.Contains(block, "custom-cron-wakeup") {
					customTodoIDs[id] = struct{}{}
				}
				if strings.Contains(block, "should-cancel") {
					cancelledFired = true
				}
			}
			tcs = append(tcs, completeTodoCalls("ack-"+strconv.Itoa(step), ids, "")...)
		}
		return chatCompletionResp("cmpl", step, "", "", tcs, nil)
	})

	cfg := botcore.Config{
		BotID:        "cron-e2e",
		DataDir:      dir,
		PollInterval: 20 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}

	// 第 1 次运行：完成 todo__defer、cron__schedule 与 cron__cancel 后立即退出重启。
	stop1 := startBotInstance(t, cfg, botcore.WithEmbeddedMCP("work", workMock))
	waitUntil(t, 2*time.Second, "cron schedule and defer request issued", func() bool {
		mu.Lock()
		ok := scheduled
		mu.Unlock()
		return ok
	})
	waitCronStatus(t, dir, "keep-cron", "pending", 2*time.Second)
	waitCronStatus(t, dir, "drop-cron", "cancelled", 2*time.Second)
	if err := stop1(); err != nil {
		t.Fatalf("stop 1: %v", err)
	}

	// 第 2 次启动：主循环先睡眠，到点后由引擎 cron 唤醒且每条只产生 1 条待办。
	stop2 := startBotInstance(t, cfg, botcore.WithEmbeddedMCP("work", workMock))
	waitUntil(t, 3*time.Second, "deferred and custom cron wakeups fired and completed after restart", func() bool {
		mu.Lock()
		seenBoth := len(deferredTodoIDs) >= 1 && len(customTodoIDs) >= 1
		mu.Unlock()
		if !seenBoth {
			return false
		}
		pending, ok := readPendingTodoCount(dir)
		return ok && pending == 0
	})
	mu.Lock()
	stepsAfterDone := step
	mu.Unlock()

	waitEnsureNotHappened(150*time.Millisecond, "确认取消的定时未触发且无重复唤醒")
	if err := stop2(); err != nil {
		t.Fatalf("Run 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deferredTodoIDs) != 1 || len(customTodoIDs) != 1 {
		t.Fatalf("expected exactly 1 deferred and 1 custom wakeup todo after restart, got deferred=%d custom=%d",
			len(deferredTodoIDs), len(customTodoIDs))
	}
	if cancelledFired {
		t.Fatal("cancelled cron entry must never fire")
	}
	if step != stepsAfterDone {
		t.Fatalf("unexpected extra LLM wakeup during quiet window: before=%d after=%d", stepsAfterDone, step)
	}
	assertCronRestartDBState(t, dir, deferredOrigID)
}

// readPendingTodoCount 只读查询 state.db 中当前 pending 状态的待办数量。
func readPendingTodoCount(dir string) (int, bool) {
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		return 0, false
	}
	defer func() { _ = db.Close() }()

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM todos WHERE status = 'pending'`).Scan(&count); err != nil {
		return 0, false
	}
	return count, true
}

// assertCronRestartDBState 校验 state.db 中 cron_jobs 与 source='cron' 的 todos 行数及终态。
func assertCronRestartDBState(t *testing.T, dir, deferredOrigID string) {
	t.Helper()
	db, err := openReadOnlyStateDB(dir)
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT title, status FROM todos WHERE source = 'cron' ORDER BY seq`)
	if err != nil {
		t.Fatalf("query cron todos: %v", err)
	}
	defer func() { _ = rows.Close() }()

	cronTodoTitles := make(map[string]int)
	totalCronTodos := 0
	for rows.Next() {
		var title, status string
		if err := rows.Scan(&title, &status); err != nil {
			t.Fatalf("scan cron todo: %v", err)
		}
		if status != "done" {
			t.Fatalf("expected cron todo %q status=done, got %q", title, status)
		}
		cronTodoTitles[title]++
		totalCronTodos++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cron todos: %v", err)
	}
	if totalCronTodos != 2 || cronTodoTitles["deferred-after-restart"] != 1 || cronTodoTitles["custom-cron-wakeup"] != 1 {
		t.Fatalf("expected exact 2 done cron todos (1 deferred, 1 custom), got total=%d counts=%v", totalCronTodos, cronTodoTitles)
	}

	cronRows, err := db.Query(`SELECT id, status FROM cron_jobs ORDER BY seq`)
	if err != nil {
		t.Fatalf("query cron_jobs: %v", err)
	}
	defer func() { _ = cronRows.Close() }()

	gotCrons := make(map[string]string)
	for cronRows.Next() {
		var id, status string
		if err := cronRows.Scan(&id, &status); err != nil {
			t.Fatalf("scan cron_job: %v", err)
		}
		gotCrons[id] = status
	}
	if err := cronRows.Err(); err != nil {
		t.Fatalf("iterate cron_jobs: %v", err)
	}
	wantCrons := map[string]string{
		"defer-todo-" + deferredOrigID: "fired",
		"keep-cron":                    "fired",
		"drop-cron":                    "cancelled",
	}
	if len(gotCrons) != len(wantCrons) {
		t.Fatalf("expected %d cron_jobs, got %v", len(wantCrons), gotCrons)
	}
	for id, wantStatus := range wantCrons {
		if gotCrons[id] != wantStatus {
			t.Fatalf("cron_job %q: expected status %q, got %q (all=%v)", id, wantStatus, gotCrons[id], gotCrons)
		}
	}
}
