package tests_test

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listParams 包装 SEP-3415 events/list 请求参数。
type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}

// listResult 包装 SEP-3415 events/list 响应。
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}

// pollParams 包装 SEP-3415 events/poll 请求参数。
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}

// pollResult 包装 SEP-3415 events/poll 响应。
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

// mockMCPServer 是端到端测试共用的进程内 MCP 假服务端。
type mockMCPServer struct {
	// name 是 MCP 服务端标识名。
	name string
	// srv 是底层 go-sdk MCP Server 实例。
	srv *mcp.Server
	// mu 保护 events 与 replied。
	mu sync.Mutex
	// events 保存待被 events/poll 拉取的事件队列。
	events []contract.EventEnvelope
	// replied 按调用顺序记录 send_message 收到的回复文本。
	replied []string
	// toolsListed 统计服务端收到 tools/list 请求的次数。
	toolsListed atomic.Int64
}

// newMockMCPServer 创建一个带 send_message 工具及 SEP-3415 事件方法的假 MCP 服务端。
func newMockMCPServer(t *testing.T, name, eventName string) *mockMCPServer {
	t.Helper()
	m := &mockMCPServer{
		name: name,
		srv:  mcp.NewServer(&mcp.Implementation{Name: name, Version: "1.0.0"}, nil),
	}
	m.srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if method == "tools/list" && err == nil {
				m.toolsListed.Add(1)
			}
			return res, err
		}
	})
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

// Name 返回 MCP 服务端名称。
func (m *mockMCPServer) Name() string { return m.name }

// ServeStream 将进程内读写流连接到 MCP Server，直至 ctx 取消。
func (m *mockMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := m.srv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

// push 向假事件流追加一条事件信封。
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

// replies 返回 send_message 已收到的回复文本副本。
func (m *mockMCPServer) replies() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.replied))
	copy(out, m.replied)
	return out
}

// toolsListCount 返回服务端已完成响应的 tools/list 请求总数。
func (m *mockMCPServer) toolsListCount() int64 {
	return m.toolsListed.Load()
}
