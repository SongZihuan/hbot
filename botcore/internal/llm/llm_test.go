package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/contract"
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
	resp, err := m.Generate(context.Background(), contract.ModelRequest{
		System:   "sys",
		Messages: []contract.Message{{Role: contract.RoleUser, Content: "hi"}},
		Tools:    []contract.ToolSpec{{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)}},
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
	resp, err := m.Generate(context.Background(), contract.ModelRequest{
		Messages: []contract.Message{{Role: contract.RoleUser, Content: "go"}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_9" || resp.StopReason != contract.StopReasonToolUse {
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
	resp, err := m.Generate(context.Background(), contract.ModelRequest{
		System:   "sys",
		Messages: []contract.Message{{Role: contract.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gotKey != "sk-ant-vault" {
		t.Fatalf("expected X-Api-Key vault injection, got %q", gotKey)
	}
	if resp.Content != "thinking" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "toolu_1" || resp.Usage.TotalTokens != 20 {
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
	// Empty object schema without properties gets properties:{}.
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
	_, err = m.Generate(context.Background(), contract.ModelRequest{
		Messages: []contract.Message{{Role: contract.RoleUser, Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid schema for tool foo") {
		t.Fatalf("expected error body surfaced, got %v", err)
	}
}
