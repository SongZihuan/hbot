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

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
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
	cases := []struct {
		name          string
		body          string
		injector      AuthInjector
		wantAuth      string
		req           llmcontract.ThinkRequest
		wantContent   string
		wantReasoning string
		wantToolName  string
		wantTotalTok  int
	}{
		{
			name: "auth_text_tool_calls_usage",
			body: `{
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
			}`,
			injector: testInjector{header: "Authorization", value: "Bearer real-vault-key"},
			wantAuth: "Bearer real-vault-key",
			req: llmcontract.ThinkRequest{
				System:   "sys",
				Messages: []llmcontract.Message{{Role: llmcontract.RoleUser, Content: "hi"}},
				Tools:    []llmcontract.ToolSpec{{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)}},
			},
			wantContent:  "calling tool",
			wantToolName: "echo",
			wantTotalTok: 15,
		},
		{
			name: "reasoning_content",
			body: `{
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
			}`,
			req: llmcontract.ThinkRequest{
				Messages: []llmcontract.Message{{Role: llmcontract.RoleUser, Content: "hi"}},
			},
			wantContent:   "ok",
			wantReasoning: "step by step",
			wantTotalTok:  6,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			hc := mockHTTPClient(func(r *http.Request) (int, string) {
				gotAuth = r.Header.Get("Authorization")
				return http.StatusOK, tc.body
			})

			m, err := NewModel(Config{
				Provider:     "openai",
				Model:        "gpt-4o-mini",
				BaseURL:      "https://openai.test/v1",
				WireMode:     WireModeChatCompletions,
				HTTPClient:   hc,
				AuthInjector: tc.injector,
			})
			if err != nil {
				t.Fatalf("NewModel: %v", err)
			}
			resp, err := m.Generate(context.Background(), tc.req)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if tc.wantAuth != "" && gotAuth != tc.wantAuth {
				t.Fatalf("expected vault key injected, got %q", gotAuth)
			}
			if resp.Content != tc.wantContent || resp.Reasoning != tc.wantReasoning || resp.Usage.TotalTokens != tc.wantTotalTok {
				t.Fatalf("unexpected response: %+v", resp)
			}
			if tc.wantToolName != "" && (len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != tc.wantToolName) {
				t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
			}
		})
	}
}

func TestAnthropicAdapter(t *testing.T) {
	cases := []struct {
		name           string
		cfg            Config
		authHeader     string
		wantAuth       string
		body           string
		req            llmcontract.ThinkRequest
		wantContent    string
		wantReasoning  string
		wantToolCallID string
		wantStopReason llmcontract.StopReason
		wantTotalTok   int
	}{
		{
			name: "anthropic",
			cfg: Config{
				Provider:     "anthropic",
				Model:        "claude-sonnet-4-20250514",
				BaseURL:      "https://anthropic.test",
				AuthInjector: testInjector{header: "X-Api-Key", value: "sk-ant-vault"},
			},
			authHeader: "X-Api-Key",
			wantAuth:   "sk-ant-vault",
			body: `{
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
			}`,
			req: llmcontract.ThinkRequest{
				System:   "sys",
				Messages: []llmcontract.Message{{Role: llmcontract.RoleUser, Content: "hi"}},
			},
			wantContent:    "thinking",
			wantReasoning:  "consider tools",
			wantToolCallID: "toolu_1",
			wantTotalTok:   20,
		},
		{
			name: "openai_responses",
			cfg: Config{
				Provider: "openai",
				Model:    "gpt-4o-mini",
				BaseURL:  "https://openai.test/v1",
				WireMode: WireModeResponses,
			},
			body: `{
				"id":"resp_1",
				"object":"response",
				"status":"completed",
				"model":"gpt-4o-mini",
				"output":[
					{"type":"function_call","id":"fc_1","call_id":"call_9","name":"ping","arguments":"{\"n\":1}"}
				],
				"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}
			}`,
			req: llmcontract.ThinkRequest{
				Messages: []llmcontract.Message{{Role: llmcontract.RoleUser, Content: "go"}},
			},
			wantToolCallID: "call_9",
			wantStopReason: llmcontract.StopReasonToolUse,
			wantTotalTok:   10,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotKey string
			hc := mockHTTPClient(func(r *http.Request) (int, string) {
				if tc.authHeader != "" {
					gotKey = r.Header.Get(tc.authHeader)
				}
				return http.StatusOK, tc.body
			})
			cfg := tc.cfg
			cfg.HTTPClient = hc

			m, err := NewModel(cfg)
			if err != nil {
				t.Fatalf("NewModel: %v", err)
			}
			resp, err := m.Generate(context.Background(), tc.req)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if tc.wantAuth != "" && gotKey != tc.wantAuth {
				t.Fatalf("expected %s vault injection, got %q", tc.authHeader, gotKey)
			}
			if tc.wantContent != "" && resp.Content != tc.wantContent {
				t.Fatalf("unexpected content: %+v", resp)
			}
			if tc.wantReasoning != "" && resp.Reasoning != tc.wantReasoning {
				t.Fatalf("unexpected reasoning: %+v", resp)
			}
			if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != tc.wantToolCallID {
				t.Fatalf("unexpected tool calls: %+v", resp)
			}
			if tc.wantStopReason != "" && resp.StopReason != tc.wantStopReason {
				t.Fatalf("unexpected stop reason: %+v", resp)
			}
			if resp.Usage.TotalTokens != tc.wantTotalTok {
				t.Fatalf("unexpected total tokens: %+v", resp)
			}
		})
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

type stubModel struct {
	fn func(context.Context, llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error)
}

func (m stubModel) Generate(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	return m.fn(ctx, req)
}

type captureEventSink struct {
	events []string
	attrs  [][]slog.Attr
}

func (s *captureEventSink) Emit(event string, attrs ...slog.Attr) {
	s.events = append(s.events, event)
	s.attrs = append(s.attrs, attrs)
}

func TestWithGuardEmitsRoundIDFromRequest(t *testing.T) {
	calls := 0
	base := stubModel{fn: func(_ context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("transient")
		}
		if req.RoundID != "round-42" {
			t.Fatalf("expected RoundID forwarded, got %q", req.RoundID)
		}
		return &llmcontract.ThinkResponse{Content: "ok"}, nil
	}}
	sink := &captureEventSink{}
	m := WithGuard(base, GuardConfig{MaxRetries: 1, RetryDelay: time.Millisecond, Events: sink})
	resp, err := m.Generate(context.Background(), llmcontract.ThinkRequest{RoundID: "round-42"})
	if err != nil || resp.Content != "ok" {
		t.Fatalf("Generate: resp=%+v err=%v", resp, err)
	}
	if len(sink.events) != 1 || sink.events[0] != "model_retry" {
		t.Fatalf("expected one model_retry event, got %v", sink.events)
	}
	var gotRound string
	for _, a := range sink.attrs[0] {
		if a.Key == "round_id" {
			gotRound = a.Value.String()
		}
	}
	if gotRound != "round-42" {
		t.Fatalf("expected round_id=round-42, got %q", gotRound)
	}
}
