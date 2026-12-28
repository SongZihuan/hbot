package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	mcp.AddTool(m.srv, &mcp.Tool{
		Name:        "wake_note",
		Description: "provide wake context note",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "WAKE_HOOK_CONTEXT_OK"}},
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
	srv          *httptest.Server
	mu           sync.Mutex
	seenHistory  []string
	sawWakeHook  bool
	calledFirst  bool
	sawCrossEp   bool
	stepInSecond bool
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
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		m.mu.Lock()
		defer m.mu.Unlock()

		var resp any
		if len(req.Messages) > 0 {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "user" {
				m.seenHistory = append(m.seenHistory, last.Content)
				if strings.Contains(last.Content, "WAKE_HOOK_CONTEXT_OK") {
					m.sawWakeHook = true
				}
				ids := extractInboxIDs(last.Content)
				rawIDs, _ := json.Marshal(map[string]any{"event_ids": ids})
				if !m.calledFirst {
					m.calledFirst = true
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
										"id":       "m1",
										"type":     "function",
										"function": map[string]any{"name": "inbox__mark_read", "arguments": string(rawIDs)},
									},
								},
							},
						}},
						"usage": map[string]any{"prompt_tokens": 6, "completion_tokens": 6, "total_tokens": 12},
					}
				} else if !m.stepInSecond {
					// Second wakeup arrives from a DIFFERENT endpoint ("work") after restart,
					// and MUST still see the earlier "im" endpoint event in the single-mind timeline!
					m.stepInSecond = true
					for _, msg := range req.Messages {
						if strings.Contains(msg.Content, "first ping") {
							m.sawCrossEp = true
						}
					}
					resp = map[string]any{
						"id":      "chatcmpl-2",
						"object":  "chat.completion",
						"created": 2,
						"model":   "test-model",
						"choices": []map[string]any{{
							"index":         0,
							"finish_reason": "tool_calls",
							"message": map[string]any{
								"role":    "assistant",
								"content": "",
								"tool_calls": []map[string]any{
									{
										"id":       "m2",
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

func TestBotCoreE2ESingleMindRestartHooksAndDynamicTools(t *testing.T) {
	dir := t.TempDir()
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
	defaultHooks := []botcore.HookSpec{
		{
			ID:           "wake_im_note",
			Slot:         botcore.HookBeforeWake,
			Tool:         "im__wake_note",
			ArgsTemplate: json.RawMessage(`{}`),
			Order:        1,
		},
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		DefaultHooks: defaultHooks,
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

	// Dynamic tool registration should update ListTools live.
	baseTools := len(inst1.ListTools())
	mcp.AddTool(imMock.srv, &mcp.Tool{Name: "status", Description: "status"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(inst1.ListTools()) <= baseTools {
		time.Sleep(25 * time.Millisecond)
	}
	if len(inst1.ListTools()) != baseTools+1 {
		t.Fatalf("expected %d tools after dynamic add, got %d", baseTools+1, len(inst1.ListTools()))
	}

	cancel1()
	if err := <-runErr1; err != nil {
		t.Fatalf("inst1.Run: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("inst1.Close: %v", err)
	}

	// Restart instance on the same DataDir; replay evt-1 (dedup) and push evt-2 from a DIFFERENT endpoint ("work").
	workMock.push("evt-2", "task.updated", "1", "do you remember im?")
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
		DefaultHooks: defaultHooks,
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

	// Explicitly replay evt-1; it must be ignored by SQLite inbox dedup.
	if err := inst2.HandleEvent(ctx2, botcore.IncomingEvent{
		EndpointID: "im",
		EventID:    "evt-1",
		EventName:  "msg.received",
		Cursor:     "1",
		Text:       "first ping",
	}); err != nil {
		t.Fatalf("replay evt-1: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		model.mu.Lock()
		n := len(model.seenHistory)
		model.mu.Unlock()
		if n >= 2 {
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
	if !model.sawWakeHook {
		t.Fatal("expected before_wake hook output WAKE_HOOK_CONTEXT_OK")
	}
	if !model.sawCrossEp {
		t.Fatalf("expected single-mind timeline continuity across endpoints (im -> work), history=%v", model.seenHistory)
	}
	if len(model.seenHistory) != 2 ||
		!strings.Contains(model.seenHistory[0], "first ping") ||
		!strings.Contains(model.seenHistory[1], "do you remember im?") {
		t.Fatalf("unexpected seenHistory: %v", model.seenHistory)
	}
}
