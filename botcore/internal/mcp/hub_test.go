package mcpclient

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mockEmbedded struct {
	server *mcp.Server
}

func (m *mockEmbedded) Name() string { return "mock" }

func (m *mockEmbedded) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.server.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func TestHubEmbeddedToolsAndEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "mock", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "echo",
		Description: "echo back text",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + args.Text}},
		}, nil, nil
	})

	var mu sync.Mutex
	delivered := false
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsList,
		func(_ context.Context, _ *mcp.ServerSession, _ *eventListParams) (*eventListResult, error) {
			return &eventListResult{
				EventListResult: contract.EventListResult{
					Events: []contract.EventDef{
						{Name: "ping.received", DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll}},
					},
				},
			}, nil
		}); err != nil {
		t.Fatalf("AddReceivingCustomMethod list: %v", err)
	}
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsPoll,
		func(_ context.Context, _ *mcp.ServerSession, p *eventPollParams) (*eventPollResult, error) {
			mu.Lock()
			defer mu.Unlock()
			if delivered || p.Cursor == "1" {
				return &eventPollResult{EventPollResult: contract.EventPollResult{NextCursor: p.Cursor}}, nil
			}
			delivered = true
			return &eventPollResult{
				EventPollResult: contract.EventPollResult{
					Events: []contract.EventEnvelope{
						{
							EventID:   "evt-1",
							EventName: "ping.received",
							Cursor:    "1",
							Timestamp: time.Now().UTC(),
							Data:      json.RawMessage(`{"text":"wake up"}`),
						},
					},
					NextCursor: "1",
				},
			}, nil
		}); err != nil {
		t.Fatalf("AddReceivingCustomMethod poll: %v", err)
	}

	hub := NewHub([]EndpointConfig{
		{ID: "mock", Kind: EndpointEmbedded, Embedded: &mockEmbedded{server: srv}},
	}, HubOptions{
		PollInterval: 50 * time.Millisecond,
		PollWaitSec:  1,
	})
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	tools := hub.ListTools()
	if len(tools) != 1 || tools[0].Name != "mock__echo" {
		t.Fatalf("unexpected tools: %+v", tools)
	}

	res, err := hub.CallTool(ctx, "mock__echo", []byte(`{"text":"hi"}`))
	if err != nil || res.Content != "echo:hi" || res.IsError {
		t.Fatalf("unexpected tool result: %+v err=%v", res, err)
	}

	select {
	case ev := <-hub.Events():
		if ev.EventID != "evt-1" || ev.Text != "wake up" || ev.Cursor != "1" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for SEP-3415 event")
	}

	// Dynamic tool registration triggers ToolListChangedHandler refresh.
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "added",
		Description: "added later",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(hub.ListTools()) == 2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected 2 tools after ToolListChanged, got %+v", hub.ListTools())
}

type fakeConn struct {
	msgs []jsonrpc.Message
	idx  int
}

func (f *fakeConn) Read(_ context.Context) (jsonrpc.Message, error) {
	if f.idx >= len(f.msgs) {
		return nil, io.EOF
	}
	m := f.msgs[f.idx]
	f.idx++
	return m, nil
}
func (f *fakeConn) Write(_ context.Context, _ jsonrpc.Message) error { return nil }
func (f *fakeConn) Close() error                                     { return nil }
func (f *fakeConn) SessionID() string                                { return "fake" }

func TestEventInterceptConn(t *testing.T) {
	var got []contract.EventEnvelope
	pingID, err := jsonrpc.MakeID(float64(1))
	if err != nil {
		t.Fatalf("MakeID: %v", err)
	}
	conn := &eventInterceptConn{
		inner: &fakeConn{
			msgs: []jsonrpc.Message{
				&jsonrpc.Request{
					Method: "notifications/events/chat.msg",
					Params: json.RawMessage(`{"eventId":"e9","cursor":"9","data":{"text":"pushed"}}`),
				},
				&jsonrpc.Request{
					ID:     pingID,
					Method: "ping",
				},
			},
		},
		onEvent: func(env contract.EventEnvelope) {
			got = append(got, env)
		},
	}

	msg, err := conn.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok || req.Method != "ping" {
		t.Fatalf("expected ping to pass through, got %+v", msg)
	}
	if len(got) != 1 || got[0].EventID != "e9" || got[0].EventName != "chat.msg" || got[0].Cursor != "9" {
		t.Fatalf("unexpected intercepted events: %+v", got)
	}
}
