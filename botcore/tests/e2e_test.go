package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

type mockMCPServer struct {
	name    string
	srv     *mcp.Server
	mu      sync.Mutex
	events  []contract.EventEnvelope
	replied []string
}

func newMockMCPServer(t *testing.T, name, eventName string) *mockMCPServer {
	t.Helper()
	m := &mockMCPServer{
		name: name,
		srv:  mcp.NewServer(&mcp.Implementation{Name: name, Version: "1.0.0"}, nil),
	}
	type sendArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(m.srv, &mcp.Tool{
		Name:        "send_message",
		Description: "send reply message",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args sendArgs) (*mcp.CallToolResult, any, error) {
		m.mu.Lock()
		m.replied = append(m.replied, args.Text)
		m.mu.Unlock()
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "sent:" + args.Text}},
		}, nil, nil
	})

	if err := mcp.AddReceivingCustomMethod(m.srv, contract.MethodEventsList,
		func(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
			return &listResult{
				EventListResult: contract.EventListResult{
					Events: []contract.EventDef{
						{Name: eventName, DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll}},
					},
				},
			}, nil
		}); err != nil {
		t.Fatalf("register list: %v", err)
	}
	if err := mcp.AddReceivingCustomMethod(m.srv, contract.MethodEventsPoll,
		func(_ context.Context, _ *mcp.ServerSession, p *pollParams) (*pollResult, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			var out []contract.EventEnvelope
			after := p.Cursor == ""
			for _, ev := range m.events {
				if after {
					out = append(out, ev)
				} else if ev.Cursor == p.Cursor {
					after = true
				}
			}
			next := p.Cursor
			if len(out) > 0 {
				next = out[len(out)-1].Cursor
			}
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     out,
					NextCursor: next,
				},
			}, nil
		}); err != nil {
		t.Fatalf("register poll: %v", err)
	}
	return m
}

func (m *mockMCPServer) Name() string { return m.name }

func (m *mockMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.srv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (m *mockMCPServer) push(id, eventName, cursor, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"chat_id": "chat-1", "text": text})
	m.events = append(m.events, contract.EventEnvelope{
		EventID:   id,
		EventName: eventName,
		Cursor:    cursor,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	})
}

func (m *mockMCPServer) replies() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.replied))
	copy(out, m.replied)
	return out
}

var inboxIDRe = regexp.MustCompile(`inbox_id=(\d+)`)

func extractInboxIDs(text string) []int64 {
	matches := inboxIDRe.FindAllStringSubmatch(text, -1)
	var out []int64
	for _, m := range matches {
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

type e2eLLMServer struct {
	srv            *httptest.Server
	mu             sync.Mutex
	seenHistory    []string
	sawAgentsMD    bool
	sawTodoRestart bool
	sawDynamicTool bool
	calledStep     int
	sawCrossEp     bool
}

func newE2ELLMServer(t *testing.T) *e2eLLMServer {
	t.Helper()
	m := &e2eLLMServer{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		m.mu.Lock()
		defer m.mu.Unlock()

		for _, tool := range req.Tools {
			if tool.Function.Name == "im__status" {
				m.sawDynamicTool = true
			}
		}

		var resp any
		if len(req.Messages) > 0 {
			for _, msg := range req.Messages {
				if msg.Role == "system" && strings.Contains(msg.Content, "PINNED_AGENTS_RULE") {
					m.sawAgentsMD = true
				}
				if msg.Role == "system" && strings.Contains(msg.Content, "E2E Tracked Task") {
					m.sawTodoRestart = true
				}
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "user" {
				m.seenHistory = append(m.seenHistory, last.Content)
				ids := extractInboxIDs(last.Content)
				rawIDs, _ := json.Marshal(map[string]any{"event_ids": ids})
				m.calledStep++
				switch m.calledStep {
				case 1:
					resp = map[string]any{
						"id":      "chatcmpl-1",
						"object":  "chat.completion",
						"created": 1,
						"model":   "test-model",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role":    "assistant",
								"content": "",
								"tool_calls": []map[string]any{
									{
										"id":       "t1",
										"type":     "function",
										"function": map[string]any{"name": "im__send_message", "arguments": `{"text":"hello back"}`},
									},
									{
										"id":       "td1",
										"type":     "function",
										"function": map[string]any{"name": "todo__create", "arguments": `{"title":"E2E Tracked Task"}`},
									},
									{
										"id":       "mem1",
										"type":     "function",
										"function": map[string]any{"name": "memory__write", "arguments": `{"name":"log.md","content":"remembered"}`},
									},
									{
										"id":       "m1",
										"type":     "function",
										"function": map[string]any{"name": "inbox__mark_read", "arguments": string(rawIDs)},
									},
								},
							},
						}},
						"usage": map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12},
					}
				default:
					if strings.Contains(last.Content, "do you remember im?") {
						for _, msg := range req.Messages {
							if strings.Contains(msg.Content, "first ping") {
								m.sawCrossEp = true
							}
						}
					}
					resp = map[string]any{
						"id":      "chatcmpl-ack",
						"object":  "chat.completion",
						"created": m.calledStep,
						"model":   "test-model",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role":    "assistant",
								"content": "",
								"tool_calls": []map[string]any{
									{
										"id":       "m-" + strconv.Itoa(m.calledStep),
										"type":     "function",
										"function": map[string]any{"name": "inbox__mark_read", "arguments": string(rawIDs)},
									},
								},
							},
						}},
						"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 5, "total_tokens": 10},
					}
				}
			}
		}
		if resp == nil {
			resp = map[string]any{
				"id":      "chatcmpl-done",
				"object":  "chat.completion",
				"created": 3,
				"model":   "test-model",
				"choices": []map[string]any{{
					"index":         0,
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "done",
					},
				}},
				"usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	return m
}

func TestBotCoreE2ESingleMindMemoryTodoAndRestart(t *testing.T) {
	dir := t.TempDir()
	memDir := filepath.Join(dir, "memory")
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		t.Fatalf("mkdir memory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "AGENTS.md"), []byte("PINNED_AGENTS_RULE"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	imMock := newMockMCPServer(t, "im", "msg.received")
	workMock := newMockMCPServer(t, "work", "task.updated")
	imMock.push("evt-1", "msg.received", "1", "first ping")

	model := newE2ELLMServer(t)
	defer model.srv.Close()
	llmCfg := botcore.LLMConfig{
		Provider:   "openai",
		Model:      "test-model",
		BaseURL:    model.srv.URL,
		WireMode:   "chat_completions",
		HTTPClient: model.srv.Client(),
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          llmCfg,
	},
		botcore.WithEmbeddedMCP("im", imMock),
		botcore.WithEmbeddedMCP("work", workMock),
	)
	if err != nil {
		t.Fatalf("botcore.New 1: %v", err)
	}
	runErr1 := make(chan error, 1)
	go func() { runErr1 <- inst1.Run(ctx1) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(imMock.replies()) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := imMock.replies(); len(got) != 1 || got[0] != "hello back" {
		t.Fatalf("expected reply 'hello back', got %v", got)
	}

	// 动态注册工具后，通过真实 MCP 事件触发下次思考，黑盒验证新工具出现在模型请求 tools 中。
	mcp.AddTool(imMock.srv, &mcp.Tool{Name: "status", Description: "status"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	time.Sleep(150 * time.Millisecond)
	imMock.push("evt-dyn", "msg.received", "2", "check tools")
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		model.mu.Lock()
		sawDyn := model.sawDynamicTool
		n := len(model.seenHistory)
		model.mu.Unlock()
		if sawDyn && n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	model.mu.Lock()
	sawDyn := model.sawDynamicTool
	model.mu.Unlock()
	if !sawDyn {
		t.Fatal("expected dynamically added tool im__status in LLM request tools")
	}

	cancel1()
	if err := <-runErr1; err != nil {
		t.Fatalf("inst1.Run: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("inst1.Close: %v", err)
	}

	// 验证 memory/log.md 与 todo.json 已落盘。
	if _, err := os.Stat(filepath.Join(dir, "todo.json")); err != nil {
		t.Fatalf("expected todo.json persisted: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(memDir, "log.md")); err != nil || string(raw) != "remembered" {
		t.Fatalf("expected memory/log.md='remembered', got %q err=%v", string(raw), err)
	}

	// 在同一 DataDir 上重启实例；经真实 MCP 通道重放 evt-1（新游标，去重），并从另一个端点推送 evt-2。
	imMock.push("evt-1", "msg.received", "3", "first ping")
	workMock.push("evt-2", "task.updated", "1", "do you remember im?")
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          llmCfg,
	},
		botcore.WithEmbeddedMCP("im", imMock),
		botcore.WithEmbeddedMCP("work", workMock),
	)
	if err != nil {
		t.Fatalf("botcore.New 2: %v", err)
	}
	runErr2 := make(chan error, 1)
	go func() { runErr2 <- inst2.Run(ctx2) }()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		model.mu.Lock()
		n := len(model.seenHistory)
		model.mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel2()
	if err := <-runErr2; err != nil {
		t.Fatalf("inst2.Run: %v", err)
	}
	if err := inst2.Close(); err != nil {
		t.Fatalf("inst2.Close: %v", err)
	}

	model.mu.Lock()
	defer model.mu.Unlock()
	if !model.sawAgentsMD {
		t.Fatal("expected AGENTS.md pinned into system prompt")
	}
	if !model.sawTodoRestart {
		t.Fatal("expected persisted active todo injected into system prompt after restart")
	}
	if !model.sawCrossEp {
		t.Fatalf("expected single-mind timeline continuity across endpoints (im -> work), history=%v", model.seenHistory)
	}
	if len(model.seenHistory) != 3 ||
		!strings.Contains(model.seenHistory[0], "first ping") ||
		!strings.Contains(model.seenHistory[1], "check tools") ||
		!strings.Contains(model.seenHistory[2], "do you remember im?") {
		t.Fatalf("unexpected seenHistory: %v", model.seenHistory)
	}
}
