package tests

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
)

func TestEventLogE2ERoundLinksModelAndToolEvents(t *testing.T) {
	dir := t.TempDir()
	imMock := newMockMCPServer(t, "im", "msg.received")
	imMock.push("evt-log-1", "msg.received", "1", "please reply")

	model := newEventLogLLMServer(t)
	defer model.Close()

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(botcore.Config{
		BotID:        "event-bot",
		DataDir:      dir,
		SystemPrompt: "event-log-e2e",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM: botcore.LLMConfig{
			Provider:   "openai",
			Model:      "test-model",
			BaseURL:    model.URL,
			WireMode:   "chat_completions",
			HTTPClient: model.Client(),
		},
	}, botcore.WithEmbeddedMCP("im", imMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	runErr := make(chan error, 1)
	go func() { runErr <- inst.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-runErr; err != nil {
			t.Errorf("inst.Run: %v", err)
		}
		_ = inst.Close()
	})

	if err := waitTodoDone(dir, "im", "evt-log-1", 4*time.Second); err != nil {
		t.Fatalf("wait todo done: %v", err)
	}

	events := waitEventLog(t, dir, 3*time.Second, func(recs []map[string]any) bool {
		return hasEvent(recs, "tool_result") && hasEvent(recs, "model_usage") && hasEvent(recs, "todo_out")
	})

	need := []string{
		"system_prompt", "round_messages", "model_think", "model_usage",
		"tool_call", "tool_start", "tool_end", "tool_result",
		"todo_in", "todo_out",
	}
	for _, name := range need {
		if !hasEvent(events, name) {
			t.Fatalf("missing event %s in %#v", name, eventNames(events))
		}
	}

	roundID := firstField(events, "round_messages", "round_id")
	if roundID == "" {
		t.Fatal("round_messages missing round_id")
	}
	for _, name := range []string{"model_think", "model_usage", "tool_call", "tool_start", "tool_end", "tool_result"} {
		if got := firstField(events, name, "round_id"); got != roundID {
			t.Fatalf("%s round_id=%q, want %q", name, got, roundID)
		}
	}

	callID := firstField(events, "tool_call", "tool_call_id")
	if callID == "" {
		t.Fatal("tool_call missing tool_call_id")
	}
	for _, name := range []string{"tool_start", "tool_end", "tool_result"} {
		if got := firstField(events, name, "tool_call_id"); got != callID {
			t.Fatalf("%s tool_call_id=%q, want %q", name, got, callID)
		}
	}

	think := firstEvent(events, "model_think")
	if think["content"] != "need to reply" {
		t.Fatalf("model_think content=%v", think["content"])
	}
	if think["reasoning"] != "plan the reply" {
		t.Fatalf("model_think reasoning=%v", think["reasoning"])
	}
	usage := firstEvent(events, "model_usage")
	if usage["total_tokens"] != float64(12) {
		t.Fatalf("model_usage total_tokens=%v", usage["total_tokens"])
	}
	prompt := firstEvent(events, "system_prompt")
	content, _ := prompt["content"].(string)
	if !strings.Contains(content, "event-log-e2e") {
		t.Fatalf("system_prompt missing host prompt: %q", content)
	}
	if firstField(events, "todo_in", "todo_id") == "" {
		t.Fatal("todo_in missing todo_id")
	}
	if firstField(events, "todo_out", "todo_id") == "" {
		t.Fatal("todo_out missing todo_id")
	}
}

func TestEventLogE2ECronFireLinksCronID(t *testing.T) {
	dir := t.TempDir()
	workMock := newMockMCPServer(t, "work", "task.event")
	workMock.push("evt-cron-log", "task.event", "1", "schedule a wakeup")

	var mu sync.Mutex
	var scheduled bool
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
		last := lastUserContent(req.Messages)
		ids := extractTodoIDs(last)
		var tcs []map[string]any
		if !scheduled && strings.Contains(last, "schedule a wakeup") && len(ids) > 0 {
			scheduled = true
			tcs = []map[string]any{
				{
					"id": "cron-1", "type": "function",
					"function": map[string]any{"name": "cron__schedule", "arguments": `{"id":"log-cron","after":"200ms","reason":"event-log-cron"}`},
				},
			}
			arg, _ := json.Marshal(map[string]string{"id": ids[0], "notes": "scheduled"})
			tcs = append(tcs, map[string]any{
				"id": "done-1", "type": "function",
				"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
			})
		} else {
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id, "notes": "done"})
				tcs = append(tcs, map[string]any{
					"id": "ack-" + itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
		}
		resp := chatToolResp("", "", tcs)
		if len(tcs) == 0 {
			resp = map[string]any{
				"id": "chatcmpl-idle", "object": "chat.completion", "created": 1, "model": "test-model",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "idle"},
				}},
				"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	inst, err := botcore.New(botcore.Config{
		BotID:        "cron-event-bot",
		DataDir:      dir,
		SystemPrompt: "cron-event-log",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM: botcore.LLMConfig{
			Provider: "openai", Model: "test-model", BaseURL: srv.URL,
			WireMode: "chat_completions", HTTPClient: srv.Client(),
		},
	}, botcore.WithEmbeddedMCP("work", workMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	runErr := make(chan error, 1)
	go func() { runErr <- inst.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-runErr; err != nil {
			t.Errorf("inst.Run: %v", err)
		}
		_ = inst.Close()
	})

	events := waitEventLog(t, dir, 4*time.Second, func(recs []map[string]any) bool {
		return hasEvent(recs, "cron_schedule") && hasEvent(recs, "cron_fire")
	})
	if firstField(events, "cron_schedule", "cron_id") != "log-cron" {
		t.Fatalf("cron_schedule cron_id=%q", firstField(events, "cron_schedule", "cron_id"))
	}
	if firstField(events, "cron_fire", "cron_id") != "log-cron" {
		t.Fatalf("cron_fire cron_id=%q", firstField(events, "cron_fire", "cron_id"))
	}
}

func newEventLogLLMServer(t *testing.T) *httptest.Server {
	t.Helper()
	var step int
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		step++
		var resp map[string]any
		ids := extractTodoIDs(lastUserContent(req.Messages))
		switch step {
		case 1:
			resp = chatToolResp("need to reply", "plan the reply", []map[string]any{{
				"id": "call-reply", "type": "function",
				"function": map[string]any{"name": "im__send_message", "arguments": `{"text":"logged reply"}`},
			}})
		default:
			var tcs []map[string]any
			for i, id := range ids {
				arg, _ := json.Marshal(map[string]string{"id": id, "notes": "done"})
				tcs = append(tcs, map[string]any{
					"id": "call-done-" + itoa(i), "type": "function",
					"function": map[string]any{"name": "todo__complete", "arguments": string(arg)},
				})
			}
			if len(tcs) == 0 {
				resp = map[string]any{
					"id": "chatcmpl-idle", "object": "chat.completion", "created": step, "model": "test-model",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "stop",
						"message": map[string]any{"role": "assistant", "content": "idle"},
					}},
					"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
				}
			} else {
				resp = chatToolResp("", "", tcs)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func chatToolResp(content, reasoning string, calls []map[string]any) map[string]any {
	msg := map[string]any{"role": "assistant", "content": content, "tool_calls": calls}
	if reasoning != "" {
		msg["reasoning_content"] = reasoning
	}
	return map[string]any{
		"id": "chatcmpl-e", "object": "chat.completion", "created": 1, "model": "test-model",
		"choices": []map[string]any{{
			"index": 0, "finish_reason": "tool_calls", "message": msg,
		}},
		"usage": map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12},
	}
}

func lastUserContent(msgs []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

func waitEventLog(t *testing.T, dir string, timeout time.Duration, ready func([]map[string]any) bool) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []map[string]any
	for time.Now().Before(deadline) {
		last = readEventLog(t, dir)
		if ready(last) {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("event log not ready: %v", eventNames(last))
	return last
}

func readEventLog(t *testing.T, dir string) []map[string]any {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "events", "*.jsonl"))
	if err != nil {
		t.Fatalf("glob events: %v", err)
	}
	var out []map[string]any
	for _, path := range matches {
		f, err := os.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				_ = f.Close()
				t.Fatalf("decode event: %v line=%s", err, line)
			}
			out = append(out, rec)
		}
		_ = f.Close()
	}
	return out
}

func hasEvent(recs []map[string]any, name string) bool {
	return firstEvent(recs, name) != nil
}

func firstEvent(recs []map[string]any, name string) map[string]any {
	for _, rec := range recs {
		if rec["event"] == name {
			return rec
		}
	}
	return nil
}

func firstField(recs []map[string]any, event, field string) string {
	rec := firstEvent(recs, event)
	if rec == nil {
		return ""
	}
	s, _ := rec[field].(string)
	return s
}

func eventNames(recs []map[string]any) []string {
	out := make([]string, 0, len(recs))
	for _, rec := range recs {
		if name, _ := rec["event"].(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
