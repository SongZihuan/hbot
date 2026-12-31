package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

type testInjector struct {
	header string
	value  string
}

func (i testInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return rtFunc(func(req *http.Request) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		cloned.Header.Set(i.header, i.value)
		return base.RoundTrip(cloned)
	})
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockHTTPClient(fn func(req *http.Request) (int, string)) *http.Client {
	return &http.Client{
		Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
			status, body := fn(req)
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}
}

func TestOpenAIChatCompletionsAdapter(t *testing.T) {
	var gotAuth string
	hc := mockHTTPClient(func(r *http.Request) (int, string) {
		gotAuth = r.Header.Get("Authorization")
		return http.StatusOK, `{
			"id":"chatcmpl-1",
			"object":"chat.completion",
			"created":1,
			"model":"gpt-4o-mini",
			"choices":[{
				"index":0,
				"finish_reason":"tool_calls",
				"message":{
					"role":"assistant",
					"content":"calling tool",
					"tool_calls":[{
						"id":"call_1",
						"type":"function",
						"function":{"name":"echo","arguments":"{\"text\":\"hi\"}"}
					}]
				}
			}],
			"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
		}`
	})

	m, err := NewModel(Config{
		Provider:     "openai",
		Model:        "gpt-4o-mini",
		BaseURL:      "https://openai.test/v1",
		WireMode:     WireModeChatCompletions,
		HTTPClient:   hc,
		AuthInjector: testInjector{header: "Authorization", value: "Bearer real-vault-key"},
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	resp, err := m.Generate(context.Background(), engine.ThinkRequest{
		System:   "sys",
		Messages: []engine.Message{{Role: engine.RoleUser, Content: "hi"}},
		Tools:    []engine.ToolSpec{{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gotAuth != "Bearer real-vault-key" {
		t.Fatalf("expected vault key injected, got %q", gotAuth)
	}
	if resp.Content != "calling tool" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "echo" || resp.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestOpenAIChatReasoningContent(t *testing.T) {
	hc := mockHTTPClient(func(_ *http.Request) (int, string) {
		return http.StatusOK, `{
			"id":"chatcmpl-r",
			"object":"chat.completion",
			"created":1,
			"model":"gpt-4o-mini",
			"choices":[{
				"index":0,
				"finish_reason":"stop",
				"message":{"role":"assistant","content":"ok","reasoning_content":"step by step"}
			}],
			"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}
		}`
	})
	m, err := NewModel(Config{
		Provider: "openai", Model: "gpt-4o-mini", BaseURL: "https://openai.test/v1",
		WireMode: WireModeChatCompletions, HTTPClient: hc,
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	resp, err := m.Generate(context.Background(), engine.ThinkRequest{
		Messages: []engine.Message{{Role: engine.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.Reasoning != "step by step" {
		t.Fatalf("reasoning=%q", resp.Reasoning)
	}
}

func TestOpenAIResponsesAdapter(t *testing.T) {
	hc := mockHTTPClient(func(_ *http.Request) (int, string) {
		return http.StatusOK, `{
			"id":"resp_1",
			"object":"response",
			"status":"completed",
			"model":"gpt-4o-mini",
			"output":[
				{"type":"function_call","id":"fc_1","call_id":"call_9","name":"ping","arguments":"{\"n\":1}"}
			],
			"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}
		}`
	})

	m, err := NewModel(Config{
		Provider:   "openai",
		Model:      "gpt-4o-mini",
		BaseURL:    "https://openai.test/v1",
		WireMode:   WireModeResponses,
		HTTPClient: hc,
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	resp, err := m.Generate(context.Background(), engine.ThinkRequest{
		Messages: []engine.Message{{Role: engine.RoleUser, Content: "go"}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_9" || resp.StopReason != engine.StopReasonToolUse {
		t.Fatalf("unexpected responses output: %+v", resp)
	}
}

func TestAnthropicAdapter(t *testing.T) {
	var gotKey string
	hc := mockHTTPClient(func(r *http.Request) (int, string) {
		gotKey = r.Header.Get("X-Api-Key")
		return http.StatusOK, `{
			"id":"msg_1",
			"type":"message",
			"role":"assistant",
			"model":"claude-sonnet-4-20250514",
			"stop_reason":"tool_use",
			"content":[
				{"type":"thinking","thinking":"consider tools","signature":"sig"},
				{"type":"text","text":"thinking"},
				{"type":"tool_use","id":"toolu_1","name":"send_message","input":{"text":"yo"}}
			],
			"usage":{"input_tokens":12,"output_tokens":8}
		}`
	})

	m, err := NewModel(Config{
		Provider:     "anthropic",
		Model:        "claude-sonnet-4-20250514",
		BaseURL:      "https://anthropic.test",
		HTTPClient:   hc,
		AuthInjector: testInjector{header: "X-Api-Key", value: "sk-ant-vault"},
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	resp, err := m.Generate(context.Background(), engine.ThinkRequest{
		System:   "sys",
		Messages: []engine.Message{{Role: engine.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gotKey != "sk-ant-vault" {
		t.Fatalf("expected X-Api-Key vault injection, got %q", gotKey)
	}
	if resp.Content != "thinking" || resp.Reasoning != "consider tools" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "toolu_1" || resp.Usage.TotalTokens != 20 {
		t.Fatalf("unexpected anthropic response: %+v", resp)
	}
}

func TestIsLoopbackHTTP(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:8080/v1", true},
		{"http://localhost:11434/v1", true},
		{"http://[::1]:8080/v1", true},
		{"http://api.example.com/v1", false},
		{"https://api.deepseek.com", false},
		{"https://127.0.0.1:8443/v1", false},
	}
	for _, tc := range cases {
		if got := isLoopbackHTTP(tc.url); got != tc.want {
			t.Fatalf("isLoopbackHTTP(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestDecodeSchemaMapSanitizesForOpenAI(t *testing.T) {
	raw := json.RawMessage(`{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"names": {"type": ["null", "array"], "items": {"type": "string"}},
			"title": {"type": ["null", "string"]},
			"args":  {"type": "object", "additionalProperties": false},
			"steps": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"meta": {"type": "object"}
					}
				}
			}
		}
	}`)
	got := decodeSchemaMap(raw)
	if _, ok := got["$schema"]; ok {
		t.Fatal("expected $schema stripped")
	}
	if _, ok := got["additionalProperties"]; ok {
		t.Fatal("expected additionalProperties stripped")
	}
	props := got["properties"].(map[string]any)
	if props["names"].(map[string]any)["type"] != "array" {
		t.Fatalf("expected names.type=array, got %v", props["names"])
	}
	if props["title"].(map[string]any)["type"] != "string" {
		t.Fatalf("expected title.type=string, got %v", props["title"])
	}
	if _, ok := props["args"].(map[string]any)["properties"].(map[string]any); !ok {
		t.Fatalf("expected args.properties map, got %v", props["args"])
	}
	stepItems := props["steps"].(map[string]any)["items"].(map[string]any)
	meta := stepItems["properties"].(map[string]any)["meta"].(map[string]any)
	if _, ok := meta["properties"].(map[string]any); !ok {
		t.Fatalf("expected nested meta.properties map, got %v", meta)
	}
	empty := decodeSchemaMap(json.RawMessage(`{"type":"object","additionalProperties":false}`))
	if _, ok := empty["properties"].(map[string]any); !ok {
		t.Fatalf("expected empty object to have properties map, got %v", empty)
	}
}

func TestOpenAIErrorIncludesBody(t *testing.T) {
	hc := mockHTTPClient(func(_ *http.Request) (int, string) {
		return http.StatusBadRequest, `{"error":{"message":"invalid schema for tool foo","type":"invalid_request_error"}}`
	})
	m, err := NewModel(Config{
		Provider:   "openai",
		Model:      "gpt-4o-mini",
		BaseURL:    "https://openai.test/v1",
		HTTPClient: hc,
	})
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	_, err = m.Generate(context.Background(), engine.ThinkRequest{
		Messages: []engine.Message{{Role: engine.RoleUser, Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid schema for tool foo") {
		t.Fatalf("expected error body surfaced, got %v", err)
	}
}

type retrySink struct {
	roundID string
	attempt int
}

func (s *retrySink) Emit(event string, attrs ...slog.Attr) {
	if event != "model_retry" {
		return
	}
	for _, attr := range attrs {
		switch attr.Key {
		case "round_id":
			s.roundID = attr.Value.String()
		case "attempt":
			s.attempt = int(attr.Value.Int64())
		}
	}
}

type stubModel struct {
	fn func(ctx context.Context, req engine.ThinkRequest) (*engine.ThinkResponse, error)
}

func (s stubModel) Generate(ctx context.Context, req engine.ThinkRequest) (*engine.ThinkResponse, error) {
	return s.fn(ctx, req)
}

func TestWithGuardLimitsAndRetries(t *testing.T) {
	now := time.Unix(1000, 0)
	attempts := 0
	base := stubModel{fn: func(_ context.Context, _ engine.ThinkRequest) (*engine.ThinkResponse, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("transient")
		}
		return &engine.ThinkResponse{Content: "ok", Usage: engine.Usage{TotalTokens: 60}}, nil
	}}
	sink := &retrySink{}
	gm := WithGuard(base, GuardConfig{
		MaxCallsPerWindow:  2,
		MaxTokensPerWindow: 50,
		Window:             time.Minute,
		MaxRetries:         1,
		RetryDelay:         time.Millisecond,
		Now:                func() time.Time { return now },
		Events:             sink,
	})

	// 第一次调用经 1 次重试后成功，并记录 60 tokens（超出 50 窗口上限）。
	resp, err := gm.Generate(engine.ContextWithRoundID(context.Background(), "7"), engine.ThinkRequest{})
	if err != nil || resp.Content != "ok" || attempts != 2 {
		t.Fatalf("expected retry success, got resp=%+v err=%v attempts=%d", resp, err, attempts)
	}
	if sink.roundID != "7" || sink.attempt != 1 {
		t.Fatalf("retry event round_id=%q attempt=%d", sink.roundID, sink.attempt)
	}
	// 第二次调用在同一窗口内因 Token 超限被拒绝。
	if _, err := gm.Generate(context.Background(), engine.ThinkRequest{}); !errors.Is(err, engine.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for token window, got %v", err)
	}
	// 推进窗口后恢复可用，再测调用次数限制。
	now = now.Add(2 * time.Minute)
	if _, err := gm.Generate(context.Background(), engine.ThinkRequest{}); err != nil {
		t.Fatalf("expected window reset success, got %v", err)
	}
	// 再次调用应触发 Token 超限或调用上限（此处 60 >= 50）。
	if _, err := gm.Generate(context.Background(), engine.ThinkRequest{}); !errors.Is(err, engine.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded after reset, got %v", err)
	}
}

func TestWithGuardCallLimit(t *testing.T) {
	now := time.Unix(2000, 0)
	base := stubModel{fn: func(_ context.Context, _ engine.ThinkRequest) (*engine.ThinkResponse, error) {
		return &engine.ThinkResponse{Content: "ok"}, nil
	}}
	gm := WithGuard(base, GuardConfig{
		MaxCallsPerWindow: 2,
		Window:            time.Minute,
		Now:               func() time.Time { return now },
	})
	for i := 0; i < 2; i++ {
		if _, err := gm.Generate(context.Background(), engine.ThinkRequest{}); err != nil {
			t.Fatalf("call %d unexpected err: %v", i, err)
		}
	}
	if _, err := gm.Generate(context.Background(), engine.ThinkRequest{}); !errors.Is(err, engine.ErrBudgetExceeded) {
		t.Fatalf("expected call limit ErrBudgetExceeded, got %v", err)
	}
}

func TestSanitizeMessagesRepairsToolBlocks(t *testing.T) {
	msgs := []engine.Message{
		{Role: engine.RoleTool, ToolResult: &engine.ToolResult{ToolCallID: "orphan", Name: "x", Content: "drop"}},
		{Role: engine.RoleAssistant, ToolCalls: []engine.ToolCall{{ID: "c1", Name: "a"}, {ID: "c2", Name: "b"}}},
		{Role: engine.RoleUser, Content: "interleaved"},
		{Role: engine.RoleTool, ToolResult: &engine.ToolResult{ToolCallID: "c2", Name: "b", Content: "b-ok"}},
		{Role: engine.RoleTool, ToolResult: &engine.ToolResult{ToolCallID: "c1", Name: "a", Content: "a-ok"}},
	}
	got := sanitizeMessages(msgs)
	if len(got) != 4 {
		t.Fatalf("expected 4 repaired messages, got %d: %+v", len(got), got)
	}
	if got[0].Role != engine.RoleAssistant {
		t.Fatalf("expected assistant first, got %+v", got[0])
	}
	if got[1].Role != engine.RoleTool || got[1].ToolResult.ToolCallID != "c1" {
		t.Fatalf("expected c1 reply second, got %+v", got[1])
	}
	if got[2].Role != engine.RoleTool || got[2].ToolResult.ToolCallID != "c2" {
		t.Fatalf("expected c2 reply third, got %+v", got[2])
	}
	if got[3].Role != engine.RoleUser || got[3].Content != "interleaved" {
		t.Fatalf("expected interleaved user last, got %+v", got[3])
	}
}
