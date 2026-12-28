// Package mcp adapts a Provider as an embedded Telegram MCP server.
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

// EventMessageReceived is the SEP-3415 event name for an incoming text message.
const EventMessageReceived = "telegram.message.received"

// Sent is a delivered message returned to a tool caller.
type Sent struct {
	MessageID int
	ChatID    int64
}

// Recorded is one incoming text message.
type Recorded struct {
	EventID   string
	EventName string
	Cursor    string
	Timestamp time.Time
	Data      json.RawMessage
}

// Provider sends Telegram messages, polls updates, and reads the event buffer.
type Provider interface {
	Run(ctx context.Context)
	Send(ctx context.Context, chatID int64, text string, replyTo int) (Sent, error)
	Events(cursor string, limit int) (events []Recorded, next string, hasMore bool, wait <-chan struct{})
}

// Server exposes Provider as a standard MCP server with SEP-3415 events.
type Server struct {
	provider Provider
	mcpSrv   *mcp.Server
}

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

type sendMessageArgs struct {
	ChatID           int64  `json:"chat_id" jsonschema:"Target Telegram chat_id from the incoming event payload"`
	Text             string `json:"text" jsonschema:"Text message content to send"`
	ReplyToMessageID int    `json:"reply_to_message_id,omitempty" jsonschema:"Optional message_id to reply to"`
}

// New registers the send_message tool and SEP-3415 event methods on p.
func New(p Provider) (*Server, error) {
	if p == nil {
		return nil, fmt.Errorf("telegram: provider is required")
	}
	s := &Server{provider: p}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-telegram", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "send_message",
		Description: "Send a text message to a Telegram chat.",
	}, s.handleSendMessage)
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsList, s.handleEventsList); err != nil {
		return nil, fmt.Errorf("telegram: register %s: %w", contract.MethodEventsList, err)
	}
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsPoll, s.handleEventsPoll); err != nil {
		return nil, fmt.Errorf("telegram: register %s: %w", contract.MethodEventsPoll, err)
	}
	s.mcpSrv = srv
	return s, nil
}

// Name returns the MCP server identifier.
func (s *Server) Name() string { return "telegram" }

// ServeStream serves Telegram MCP traffic and starts polling over rw until ctx is cancelled.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	return s.serve(ctx, &mcp.IOTransport{Reader: rw, Writer: rw})
}

// ServeStdio runs the Telegram server as a standalone stdio MCP server.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.serve(ctx, &mcp.StdioTransport{})
}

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

func (s *Server) handleSendMessage(ctx context.Context, _ *mcp.CallToolRequest, args sendMessageArgs) (*mcp.CallToolResult, any, error) {
	msg, err := s.provider.Send(ctx, args.ChatID, args.Text, args.ReplyToMessageID)
	if err != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			IsError: true,
		}, nil, nil
	}
	out, _ := json.Marshal(map[string]any{
		"message_id": msg.MessageID,
		"chat_id":    msg.ChatID,
	})
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
	}, nil, nil
}

func (s *Server) handleEventsList(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
	return &listResult{
		EventListResult: contract.EventListResult{
			Events: []contract.EventDef{
				{
					Name:          EventMessageReceived,
					Description:   "Incoming text message from Telegram",
					InputSchema:   json.RawMessage(`{"type":"object"}`),
					PayloadSchema: json.RawMessage(`{"type":"object","properties":{"chat_id":{"type":"integer"},"message_id":{"type":"integer"},"text":{"type":"string"}}}`),
					DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll},
				},
			},
		},
	}, nil
}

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
		events, nextCursor, hasMore, waitCh := s.provider.Events(p.Cursor, limit)
		if len(events) > 0 || waitDur == 0 || time.Now().After(deadline) {
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     toEnvelopes(events),
					NextCursor: nextCursor,
					HasMore:    hasMore,
				},
			}, nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: nextCursor},
			}, nil
		}
		timer := time.NewTimer(rem)
		select {
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
			return &pollResult{
				EventPollResult: contract.EventPollResult{NextCursor: nextCursor},
			}, nil
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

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
