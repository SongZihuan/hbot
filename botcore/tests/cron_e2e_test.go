package tests_test

import (
	"encoding/json"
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
	var deferredWakeCount int
	var customWakeCount int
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
			deferArgs, _ := json.Marshal(map[string]string{"id": ids[0], "after": "350ms", "reason": "deferred-after-restart"})
			tcs = []map[string]any{
				toolCallParam("d1", "todo__defer", string(deferArgs)),
				toolCallParam("c1", "cron__schedule", `{"id":"keep-cron","after":"350ms","reason":"custom-cron-wakeup"}`),
				toolCallParam("c2", "cron__schedule", `{"id":"drop-cron","after":"300ms","reason":"should-cancel"}`),
				toolCallParam("c3", "cron__cancel", `{"id":"drop-cron"}`),
			}
		} else {
			if strings.Contains(last.Content, "deferred-after-restart") {
				deferredWakeCount++
			}
			if strings.Contains(last.Content, "custom-cron-wakeup") {
				customWakeCount++
			}
			if strings.Contains(last.Content, "should-cancel") {
				cancelledFired = true
			}
			tcs = append(tcs, completeTodoCalls("ack-"+string(rune('0'+step)), ids, "")...)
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
	waitUntil(t, 3*time.Second, "deferred and custom cron wakeups fired after restart", func() bool {
		mu.Lock()
		ok := deferredWakeCount >= 1 && customWakeCount >= 1
		mu.Unlock()
		return ok
	})
	waitEnsureNotHappened(150*time.Millisecond, "确认取消的定时未触发且无重复唤醒")
	if err := stop2(); err != nil {
		t.Fatalf("Run 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if deferredWakeCount != 1 || customWakeCount != 1 {
		t.Fatalf("expected exactly 1 deferred and 1 custom wakeup after restart, got deferred=%d custom=%d", deferredWakeCount, customWakeCount)
	}
	if cancelledFired {
		t.Fatal("cancelled cron entry must never fire")
	}
}
