package tests_test

import (
	"bufio"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
)

func TestEventLogE2ERoundLinksModelAndToolEvents(t *testing.T) {
	dir := t.TempDir()
	imMock := newMockMCPServer(t, "im", "msg.received")
	imMock.push("evt-log-1", "msg.received", "1", "please reply")

	model := newEventLogLLMServer(t)

	startBotInstance(t, botcore.Config{
		BotID:        "event-bot",
		DataDir:      dir,
		SystemPrompt: "event-log-e2e",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(model),
	}, botcore.WithEmbeddedMCP("im", imMock))

	waitTodoDone(t, dir, "im", "evt-log-1", 4*time.Second)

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

func newEventLogLLMServer(t *testing.T) *httptest.Server {
	t.Helper()
	var step int
	return newMockLLMServer(t, func(req chatCompletionRequest) map[string]any {
		step++
		ids := extractTodoIDs(lastUserContent(req.Messages))
		if step == 1 {
			return chatCompletionResp(
				"chatcmpl-e", 1, "need to reply", "plan the reply",
				[]map[string]any{toolCallParam("call-reply", "im__send_message", `{"text":"logged reply"}`)},
				map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12},
			)
		}
		tcs := completeTodoCalls("call-done", ids, "done")
		if len(tcs) == 0 {
			return chatCompletionResp("chatcmpl-idle", step, "idle", "", nil, map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5})
		}
		return chatCompletionResp("chatcmpl-e", 1, "", "", tcs, map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12})
	})
}

func waitEventLog(t *testing.T, dir string, timeout time.Duration, ready func([]map[string]any) bool) []map[string]any {
	t.Helper()
	var last []map[string]any
	waitUntil(t, timeout, "event log ready", func() bool {
		last = readEventLog(t, dir)
		return ready(last)
	})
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
