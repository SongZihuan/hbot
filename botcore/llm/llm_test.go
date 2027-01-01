package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	"github.com/SongZihuan/hbot/botcore/llm"
)

// testInjector 在 HTTP 传输边界注入固定测试鉴权头。
type testInjector struct {
	// header 是要注入的 HTTP 请求头名称。
	header string
	// value 是要注入的 HTTP 请求头取值。
	value string
}

// RoundTripper 包装底层 RoundTripper，在克隆请求上设置测试鉴权头。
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

// rtFunc 把普通函数适配为 [http.RoundTripper]。
type rtFunc func(*http.Request) (*http.Response, error)

// RoundTrip 调用底层函数完成一次 HTTP 往返。
func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// newJSONTestServer 启动返回固定 JSON 响应的 HTTPS httptest 假服务并记录请求回调。
//
// 使用 TLS 是因为 openai-go/v4 的 WithUnsafeAllowHTTP 在明文回环 HTTP 下会绕过自定义 Transport，
// 导致无法验证 [llm.AuthInjector] 注入；HTTPS 会保留 [httptest.Server.Client] 及其 Transport 包装链。
func newJSONTestServer(t *testing.T, body string, onRequest func(*http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if onRequest != nil {
			onRequest(r)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAIChatCompletionsAdapter(t *testing.T) {
	cases := []struct {
		name          string
		body          string
		injector      llm.AuthInjector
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
			srv := newJSONTestServer(t, tc.body, func(r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
			})

			m, err := llm.NewModel(llm.Config{
				Provider:     "openai",
				Model:        "gpt-4o-mini",
				BaseURL:      srv.URL,
				WireMode:     llm.WireModeChatCompletions,
				HTTPClient:   srv.Client(),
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
		cfg            llm.Config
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
			cfg: llm.Config{
				Provider:     "anthropic",
				Model:        "claude-sonnet-4-20250514",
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
			cfg: llm.Config{
				Provider: "openai",
				Model:    "gpt-4o-mini",
				WireMode: llm.WireModeResponses,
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
			srv := newJSONTestServer(t, tc.body, func(r *http.Request) {
				if tc.authHeader != "" {
					gotKey = r.Header.Get(tc.authHeader)
				}
			})
			cfg := tc.cfg
			cfg.BaseURL = srv.URL
			cfg.HTTPClient = srv.Client()

			m, err := llm.NewModel(cfg)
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
				t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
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

// stubModel 是用于测试 [llm.WithGuard] 装饰器的桩模型实现。
type stubModel struct {
	// fn 处理单次模型调用并返回预设响应或错误。
	fn func(context.Context, llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error)
}

// Generate 转发请求给预设回调函数。
func (m stubModel) Generate(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	return m.fn(ctx, req)
}

// captureRunLogSink 记录测试期间收到的运行日志条目名称与属性。
type captureRunLogSink struct {
	// events 按接收顺序保存事件名。
	events []string
	// attrs 保存与 events 一一对应的事件属性切片。
	attrs [][]slog.Attr
}

// Emit 追加一条事件记录。
func (s *captureRunLogSink) Emit(event string, attrs ...slog.Attr) {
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
	sink := &captureRunLogSink{}
	m := llm.WithGuard(base, llm.GuardConfig{MaxRetries: 1, RetryDelay: time.Millisecond, RunLog: sink})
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
