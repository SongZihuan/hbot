package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
)

const e2eReminderText = "这条待办尚未处理，请清掉或挂 cron 延后"

func e2eTodoBlock(content, id string) string {
	marker := "[todo id=" + id
	start := strings.Index(content, marker)
	if start < 0 {
		return ""
	}
	rest := content[start:]
	next := strings.Index(rest[len(marker):], "\n[todo id=")
	if next < 0 {
		return rest
	}
	return rest[:len(marker)+next]
}

func TestBotCoreE2EUnhandledTodoReminderDeferAndComplete(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	workMock.push("evt-a", "task.event", "1", "finish-first")
	workMock.push("evt-b", "task.event", "2", "defer-after-reminder")

	var mu sync.Mutex
	var step int
	var bSeenCount int
	var bFirstHadReminder bool
	var bSecondHadReminder bool
	var completedItemSeenOnRemind bool
	var deferredB bool
	var cronWakeCount int
	var cronWakeHadReminder bool
	var completedID string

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
		last := req.Messages[len(req.Messages)-1].Content
		ids := extractTodoIDs(last)
		step++

		var tcs []map[string]any
		var content string
		for i, id := range ids {
			block := e2eTodoBlock(last, id)
			hasRem := strings.Contains(block, e2eReminderText)
			switch {
			case strings.Contains(block, "cron-rewake-b"):
				cronWakeCount++
				if hasRem {
					cronWakeHadReminder = true
				}
				arg, _ := json.Marshal(map[string]string{"id": id, "notes": "cron handled"})
				tcs = append(tcs, map[string]any{
					"id": "done-cron-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			case strings.Contains(block, "finish-first"):
				completedID = id
				arg, _ := json.Marshal(map[string]string{"id": id, "notes": "done immediately"})
				tcs = append(tcs, map[string]any{
					"id": "done-a-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			case strings.Contains(block, "defer-after-reminder"):
				bSeenCount++
				if bSeenCount == 1 {
					bFirstHadReminder = hasRem
					content = "leaving evt-b unhandled this round"
					continue
				}
				bSecondHadReminder = hasRem
				if completedID != "" && strings.Contains(last, "[todo id="+completedID) {
					completedItemSeenOnRemind = true
				}
				deferredB = true
				arg, _ := json.Marshal(map[string]string{"id": id, "after": "150ms", "reason": "cron-rewake-b"})
				tcs = append(tcs, map[string]any{
					"id": "defer-b-" + strconv.Itoa(step) + "-" + strconv.Itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__defer", "arguments": string(arg)},
				})
			}
		}

		finishReason := "stop"
		if len(tcs) > 0 {
			finishReason = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl", "object": "chat.completion", "created": step, "model": "test-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": finishReason,
				"message": map[string]any{"role": "assistant", "content": content, "tool_calls": tcs},
			}},
			"usage": map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4},
		})
	}))
	defer srv.Close()

	cfg := botcore.Config{
		BotID:        "todo-reminder-e2e",
		DataDir:      dir,
		PollInterval: 20 * time.Millisecond,
		PollWaitSec:  1,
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

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := deferredB && cronWakeCount >= 1
		mu.Unlock()
		if ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if bSeenCount != 2 {
		t.Fatalf("expected evt-b seen exactly 2 times before deferring, got %d", bSeenCount)
	}
	if bFirstHadReminder {
		t.Fatal("evt-b must not carry reminder on its first wakeup")
	}
	if !bSecondHadReminder {
		t.Fatal("evt-b must carry explicit reminder on its next wakeup")
	}
	if completedItemSeenOnRemind {
		t.Fatal("completed evt-a must not reappear or be reminded on the next round")
	}
	if cronWakeCount != 1 {
		t.Fatalf("expected exactly 1 cron wakeup, got %d", cronWakeCount)
	}
	if cronWakeHadReminder {
		t.Fatal("fresh cron wakeup todo must not carry unhandled reminder")
	}
}
