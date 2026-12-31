package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EventMessage 是收到 IRC 私聊时的 SEP-3415 事件名。
const EventMessage = "message"

// Sent 是返回给工具调用方的投递结果。
type Sent struct {
	Nick  string
	Lines int
}

// Recorded 是一条入站私聊。
type Recorded struct {
	EventID   string
	EventName string
	Cursor    string
	Timestamp time.Time
	Data      json.RawMessage
}

// EventPage 是一次事件缓冲读取结果。
type EventPage struct {
	Events  []Recorded
	Next    string
	HasMore bool
	Wait    <-chan struct{}
}

// Provider 发送 IRC 私聊、维持连接并读取事件缓冲。
type Provider interface {
	Run(ctx context.Context)
	Send(ctx context.Context, nick, text string) (Sent, error)
	Events(cursor string, limit int) EventPage
}

// Server 把 Provider 暴露为带 SEP-3415 事件的标准 MCP 服务器。
type Server struct {
	provider Provider
	mcpSrv   *mcp.Server
}

// listParams 包装 SEP-3415 events/list 请求。
type listParams struct {
	mcp.ParamsBase
	contract.EventListParams
}

// listResult 包装 SEP-3415 events/list 响应。
type listResult struct {
	mcp.ResultBase
	contract.EventListResult
}

// pollParams 包装 SEP-3415 events/poll 请求。
type pollParams struct {
	mcp.ParamsBase
	contract.EventPollParams
}

// pollResult 包装 SEP-3415 events/poll 响应。
type pollResult struct {
	mcp.ResultBase
	contract.EventPollResult
}

// sendMessageArgs 是 send_message 工具的入参。
type sendMessageArgs struct {
	Nick string `json:"nick" jsonschema:"Target IRC nickname from the incoming event payload from_nick"`
	Text string `json:"text" jsonschema:"Text message content to send"`
}

// New 在 p 上注册 send_message 工具和 SEP-3415 事件方法。
func New(p Provider) (*Server, error) {
	if p == nil {
		return nil, fmt.Errorf("irc: provider is required")
	}
	s := &Server{provider: p}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-irc", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a private IRC message to a nickname. Use from_nick from the incoming irc event. Fails if the server reports the target is missing or cannot receive the message.",
	}, s.handleSendMessage)
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsList, s.handleEventsList); err != nil {
		return nil, fmt.Errorf("irc: register %s: %w", contract.MethodEventsList, err)
	}
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsPoll, s.handleEventsPoll); err != nil {
		return nil, fmt.Errorf("irc: register %s: %w", contract.MethodEventsPoll, err)
	}
	s.mcpSrv = srv
	return s, nil
}

// Name 返回 MCP 服务器标识。
func (s *Server) Name() string { return "irc" }

// ServeStream 在 rw 上提供 IRC MCP 服务，并在 ctx 取消前维持 IRC 连接。
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	return s.serve(ctx, &mcp.IOTransport{Reader: rw, Writer: rw})
}

// ServeStdio 把 IRC 服务器作为独立 stdio MCP 服务运行。
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.serve(ctx, &mcp.StdioTransport{})
}

// serve 启动 IRC 连接循环，并在 transport 上提供 MCP 直到 ctx 取消。
func (s *Server) serve(ctx context.Context, transport mcp.Transport) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.provider.Run(runCtx)
	}()

	ss, err := s.mcpSrv.Connect(runCtx, transport, nil)
	if err != nil {
		cancel()
		wg.Wait()
		return err
	}
	defer func() {
		_ = ss.Close()
		cancel()
		wg.Wait()
	}()
	<-runCtx.Done()
	return nil
}

// handleSendMessage 执行 send_message 工具。
func (s *Server) handleSendMessage(ctx context.Context, _ *mcp.CallToolRequest, args sendMessageArgs) (*mcp.CallToolResult, any, error) {
	msg, err := s.provider.Send(ctx, args.Nick, args.Text)
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			IsError: true,
		}, nil, nil
	}
	out, _ := json.Marshal(map[string]any{
		"nick":  msg.Nick,
		"lines": msg.Lines,
	})
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
	}, nil, nil
}

// handleEventsList 返回 IRC 通道支持的事件定义。
func (s *Server) handleEventsList(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
	return &listResult{
		EventListResult: contract.EventListResult{
			Events: []contract.EventDef{
				{
					Name:          EventMessage,
					Description:   "Incoming private message from IRC",
					InputSchema:   json.RawMessage(`{"type":"object"}`),
					PayloadSchema: json.RawMessage(`{"type":"object","properties":{"from_nick":{"type":"string"},"target":{"type":"string"},"text":{"type":"string"},"msgid":{"type":"string"},"time":{"type":"string"}}}`),
					DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll},
				},
			},
		},
	}, nil
}

// handleEventsPoll 按游标拉取入站私聊，必要时等待新事件。
func (s *Server) handleEventsPoll(ctx context.Context, _ *mcp.ServerSession, p *pollParams) (*pollResult, error) {
	waitDur := time.Duration(p.WaitSeconds) * time.Second
	if waitDur < 0 {
		waitDur = 0
	}
	if waitDur > 30*time.Second {
		waitDur = 30 * time.Second
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 20
	}

	deadline := time.Now().Add(waitDur)
	for {
		page := s.provider.Events(p.Cursor, limit)
		if len(page.Events) > 0 || waitDur == 0 || time.Now().After(deadline) {
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     toEnvelopes(page.Events),
					NextCursor: page.Next,
					HasMore:    page.HasMore,
				},
			}, nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: page.Next},
			}, nil
		}
		timer := time.NewTimer(rem)
		select {
		case <-page.Wait:
			timer.Stop()
		case <-timer.C:
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: page.Next},
			}, nil
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

// toEnvelopes 把内部记录转换成 SEP-3415 信封。
func toEnvelopes(events []Recorded) []contract.EventEnvelope {
	if len(events) == 0 {
		return nil
	}
	out := make([]contract.EventEnvelope, len(events))
	for i, ev := range events {
		out[i] = contract.EventEnvelope{
			EventID:   ev.EventID,
			EventName: ev.EventName,
			Cursor:    ev.Cursor,
			Timestamp: ev.Timestamp,
			Data:      ev.Data,
		}
	}
	return out
}
