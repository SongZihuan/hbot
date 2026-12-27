package tests

import (
	"context"
	"encoding/json"
	"io"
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
	srv     *mcp.Server
	mu      sync.Mutex
	events  []contract.EventEnvelope
	replied []string
}

func newMockMCPServer(t *testing.T) *mockMCPServer {
	t.Helper()
	m := &mockMCPServer{
		srv: mcp.NewServer(&mcp.Implementation{Name: "mock-im", Version: "1.0.0"}, nil),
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
						{Name: "msg.received", DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll}},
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

func (m *mockMCPServer) Name() string { return "mock-im" }

func (m *mockMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.srv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (m *mockMCPServer) push(id, cursor, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"session_id": "chat-1", "text": text})
	m.events = append(m.events, contract.EventEnvelope{
		EventID:   id,
		EventName: "msg.received",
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

type e2eModel struct {
	mu           sync.Mutex
	seenHistory  []string
	calledFirst  bool
}

func (m *e2eModel) Generate(_ context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	last := req.Messages[len(req.Messages)-1]
	if last.Role == contract.RoleUser {
		m.seenHistory = append(m.seenHistory, last.Content)
		if !m.calledFirst {
			m.calledFirst = true
			return &contract.ModelResponse{
				ToolCalls: []contract.ToolCall{
					{ID: "t1", Name: "im__send_message", Arguments: json.RawMessage(`{"text":"hello back"}`)},
				},
				Usage:      contract.Usage{TotalTokens: 12},
				StopReason: contract.StopReasonToolUse,
			}, nil
		}
		// Second wakeup after restart should see previous conversation messages!
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "first ping") {
				return &contract.ModelResponse{
					Content:    "remembered first ping",
					Usage:      contract.Usage{TotalTokens: 10},
					StopReason: contract.StopReasonEndTurn,
				}, nil
			}
		}
		return &contract.ModelResponse{Content: "forgot history"}, nil
	}
	return &contract.ModelResponse{
		Content:    "done",
		Usage:      contract.Usage{TotalTokens: 5},
		StopReason: contract.StopReasonEndTurn,
	}, nil
}

func TestBotCoreE2EWithRestartAndDynamicTools(t *testing.T) {
	dir := t.TempDir()
	mock := newMockMCPServer(t)
	mock.push("evt-1", "1", "first ping")

	model := &e2eModel{}
	ctx1, cancel1 := context.WithCancel(context.Background())
	inst1, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
	}, botcore.WithEmbeddedMCP("im", mock), botcore.WithModel(model))
	if err != nil {
		t.Fatalf("botcore.New 1: %v", err)
	}
	runErr1 := make(chan error, 1)
	go func() { runErr1 <- inst1.Run(ctx1) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(mock.replies()) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := mock.replies(); len(got) != 1 || got[0] != "hello back" {
		t.Fatalf("expected reply 'hello back', got %v", got)
	}

	// Dynamic tool registration should update ListTools live.
	mcp.AddTool(mock.srv, &mcp.Tool{Name: "status", Description: "status"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(inst1.ListTools()) < 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if len(inst1.ListTools()) != 2 {
		t.Fatalf("expected 2 tools after dynamic add, got %+v", inst1.ListTools())
	}

	cancel1()
	if err := <-runErr1; err != nil {
		t.Fatalf("inst1.Run: %v", err)
	}
	if err := inst1.Close(); err != nil {
		t.Fatalf("inst1.Close: %v", err)
	}

	// Restart instance on the same DataDir; replay evt-1 (dedup) and add evt-2.
	mock.push("evt-2", "2", "do you remember?")
	ctx2, cancel2 := context.WithCancel(context.Background())
	inst2, err := botcore.New(botcore.Config{
		BotID:        "test-bot",
		DataDir:      dir,
		SystemPrompt: "test",
		PollInterval: 30 * time.Millisecond,
		PollWaitSec:  1,
	}, botcore.WithEmbeddedMCP("im", mock), botcore.WithModel(model))
	if err != nil {
		t.Fatalf("botcore.New 2: %v", err)
	}
	runErr2 := make(chan error, 1)
	go func() { runErr2 <- inst2.Run(ctx2) }()

	// Explicitly replay evt-1; it must be ignored by SQLite dedup.
	if err := inst2.HandleEvent(ctx2, botcore.IncomingEvent{
		EndpointID: "im",
		EventID:    "evt-1",
		EventName:  "msg.received",
		Cursor:     "1",
		SessionID:  "im:chat-1",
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
	if len(model.seenHistory) != 2 ||
		!strings.Contains(model.seenHistory[0], "first ping") ||
		!strings.Contains(model.seenHistory[0], "chat-1") ||
		!strings.Contains(model.seenHistory[1], "do you remember?") {
		t.Fatalf("unexpected seenHistory: %v", model.seenHistory)
	}
}
