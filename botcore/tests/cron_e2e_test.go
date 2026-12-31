package tests

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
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

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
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
				{
					"id": "d1", "type": "function",
					"function": map[string]any{"name": "todo__defer", "arguments": string(deferArgs)},
				},
				{
					"id": "c1", "type": "function",
					"function": map[string]any{"name": "cron__schedule", "arguments": `{"id":"keep-cron","after":"350ms","reason":"custom-cron-wakeup"}`},
				},
				{
					"id": "c2", "type": "function",
					"function": map[string]any{"name": "cron__schedule", "arguments": `{"id":"drop-cron","after":"300ms","reason":"should-cancel"}`},
				},
				{
					"id": "c3", "type": "function",
					"function": map[string]any{"name": "cron__cancel", "arguments": `{"id":"drop-cron"}`},
				},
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
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:        "cron-e2e",
		DataDir:      dir,
		PollInterval: 20 * time.Millisecond,
		PollWaitSec:  1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	// 第 1 次运行：完成 todo__defer、cron__schedule 与 cron__cancel 后立即退出重启。
	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New 1: %v", err)
	}
	errCh1 := make(chan error, 1)
	go func() { errCh1 <- inst1.Run(ctx1) }()
	var (
		stopOnce sync.Once
		runErr1  error
	)
	stop1 := func() error {
		stopOnce.Do(func() {
			cancel1()
			runErr1 = <-errCh1
			if err := inst1.Close(); err != nil && runErr1 == nil {
				runErr1 = err
			}
		})
		return runErr1
	}
	t.Cleanup(func() { _ = stop1() })
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := scheduled
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitCronStatus(t, dir, "keep-cron", "pending", 2*time.Second)
	waitCronStatus(t, dir, "drop-cron", "cancelled", 2*time.Second)
	if err := stop1(); err != nil {
		t.Fatalf("stop 1: %v", err)
	}

	// 第 2 次启动：主循环先睡眠，到点后由引擎 cron 唤醒且每条只产生 1 条待办。
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New 2: %v", err)
	}
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- inst2.Run(ctx2) }()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := deferredWakeCount >= 1 && customWakeCount >= 1
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if err := inst2.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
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

func TestBotCoreE2ECronTriggersUrgentThinking(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	toolStarted := make(chan struct{})
	var startOnce sync.Once
	releaseSlow := make(chan struct{})
	mcp.AddTool(workMock.srv, &mcp.Tool{Name: "slow_op", Description: "slow bg-capable op"},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			startOnce.Do(func() { close(toolStarted) })
			select {
			case <-releaseSlow:
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "cron-urgent-bg-done"}}}, nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		})
	workMock.push("evt-1", "task.event", "1", "schedule then block")

	var mu sync.Mutex
	var step int
	var sawReceipt, sawCronWake, sawBGResult bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		for _, m := range req.Messages {
			if m.Role == "tool" && m.ToolCallID == "call-slow" && strings.Contains(m.Content, `"status":"running"`) {
				sawReceipt = true
			}
		}
		var tcs []map[string]any
		if step == 1 && strings.Contains(last.Content, "schedule then block") {
			tcs = []map[string]any{
				{
					"id": "call-cron", "type": "function",
					"function": map[string]any{"name": "cron__schedule", "arguments": `{"id":"urgent-cron","after":"120ms","reason":"cron-urgent-ping"}`},
				},
				{
					"id": "call-slow", "type": "function",
					"function": map[string]any{"name": "work__slow_op", "arguments": `{}`},
				},
			}
		} else {
			if strings.Contains(last.Content, "cron-urgent-ping") {
				sawCronWake = true
			}
			if strings.Contains(last.Content, "cron-urgent-bg-done") {
				sawBGResult = true
			}
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:         "cron-urgent-e2e",
		DataDir:       dir,
		ActionTimeout: 10 * time.Second,
		PollInterval:  20 * time.Millisecond,
		PollWaitSec:   1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(cfg, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- inst.Run(ctx) }()

	select {
	case <-toolStarted:
	case <-time.After(3 * time.Second):
		cancel()
		if runErr := <-errCh; runErr != nil {
			t.Errorf("Run: %v", runErr)
		}
		_ = inst.Close()
		t.Fatal("work__slow_op did not start")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawReceipt && sawCronWake
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if !sawReceipt || !sawCronWake {
		mu.Unlock()
		close(releaseSlow)
		cancel()
		if runErr := <-errCh; runErr != nil {
			t.Errorf("Run: %v", runErr)
		}
		_ = inst.Close()
		t.Fatalf("expected cron firing during foreground tool to trigger urgent handoff (receipt=%v wake=%v)", sawReceipt, sawCronWake)
	}
	mu.Unlock()

	close(releaseSlow)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := sawBGResult
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawBGResult {
		t.Fatal("expected background completion result after cron urgent handoff")
	}
}

func TestBotCoreE2ELegacyClockJSONMigration(t *testing.T) {
	dir := t.TempDir()
	clockData := map[string]any{
		"next_event_seq": 2,
		"next_alarm_seq": 2,
		"alarms": map[string]any{
			"legacy-soon": map[string]any{
				"id":      "legacy-soon",
				"fire_at": time.Now().UTC().Add(150 * time.Millisecond).Format(time.RFC3339Nano),
				"reason":  "migrated-future-alarm",
			},
		},
		"fired_events": []map[string]any{
			{
				"eventId":   "clock-1-unconsumed",
				"eventName": "clock.wakeup",
				"cursor":    "1",
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"data":      map[string]any{"text": "migrated-unconsumed-event"},
			},
		},
	}
	raw, _ := json.MarshalIndent(clockData, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "clock.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var step int
	var unconsumedCount, futureCount int
	var futureCompleted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string `json:"role"`
				Content    string `json:"content"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		last := req.Messages[len(req.Messages)-1]
		ids := extractTodoIDs(last.Content)
		step++
		if strings.Contains(last.Content, "migrated-future-alarm") {
			futureCount++
			futureCompleted = true
		}
		if strings.Contains(last.Content, "migrated-unconsumed-event") {
			unconsumedCount++
		}
		var tcs []map[string]any
		for i, id := range ids {
			arg, _ := json.Marshal(map[string]string{"id": id})
			tcs = append(tcs, map[string]any{
				"id": "ack-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
				"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": "", "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:        "clock-mig-e2e",
		DataDir:      dir,
		PollInterval: 20 * time.Millisecond,
		PollWaitSec:  1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}

	// 第 1 次启动：消费迁移的未消费事件与未来闹钟。
	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(cfg)
	if err != nil {
		t.Fatalf("New 1: %v", err)
	}
	errCh1 := make(chan error, 1)
	go func() { errCh1 <- inst1.Run(ctx1) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := unconsumedCount >= 1 && futureCompleted
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 等待最后一次 todo__complete 落盘完成再关闭，避免取消打断在途提交导致重启恢复重放。
	time.Sleep(150 * time.Millisecond)
	cancel1()
	if err := <-errCh1; err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}

	// 第 2 次启动：不得重复产生迁移条目。
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(cfg)
	if err != nil {
		t.Fatalf("New 2: %v", err)
	}
	errCh2 := make(chan error, 1)
	go func() { errCh2 <- inst2.Run(ctx2) }()
	time.Sleep(150 * time.Millisecond)
	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if err := inst2.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if unconsumedCount != 1 || futureCount != 1 {
		t.Fatalf("expected each migrated clock item delivered once, got unconsumed=%d future=%d", unconsumedCount, futureCount)
	}
}

// waitCronStatus 等到 state.db 中指定 cron 条目达到目标状态，避免在工具尚未落盘时取消主循环。
func waitCronStatus(t *testing.T, dir, id, status string, timeout time.Duration) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer func() { _ = db.Close() }()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var got string
		err := db.QueryRow(`SELECT status FROM cron_jobs WHERE id = ?`, id).Scan(&got)
		if err == nil && got == status {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("cron %s did not reach status %s", id, status)
}
