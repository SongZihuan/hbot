// Package telegram is the facade for the Telegram service and its MCP server.
package telegram

import (
	"context"

	"github.com/SongZihuan/hbot/telegram/internal/mcp"
	"github.com/SongZihuan/hbot/telegram/internal/service"
)

// Service polls Telegram and buffers incoming text messages.
type Service = service.Service

// Config configures the Telegram service.
type Config = service.Config

// Server is the embedded Telegram MCP server.
type Server = mcp.Server

// ErrInvalidConfig indicates a telegram Config failed validation.
var ErrInvalidConfig = service.ErrInvalidConfig

// EventMessageReceived is the SEP-3415 event name emitted for incoming Telegram text messages.
const EventMessageReceived = service.EventMessageReceived

// NewService opens the Telegram service. It does not start polling.
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewServer adapts svc as an embedded MCP server.
func NewServer(svc *Service) (*Server, error) {
	if svc == nil {
		return mcp.New(nil)
	}
	return mcp.New(providerAdapter{svc: svc})
}

type providerAdapter struct{ svc *service.Service }

func (a providerAdapter) Run(ctx context.Context) { a.svc.Run(ctx) }

func (a providerAdapter) Send(ctx context.Context, chatID int64, text string, replyTo int) (mcp.Sent, error) {
	msg, err := a.svc.Send(ctx, chatID, text, replyTo)
	if err != nil {
		return mcp.Sent{}, err
	}
	return mcp.Sent{MessageID: msg.MessageID, ChatID: msg.ChatID}, nil
}

func (a providerAdapter) Events(cursor string, limit int) ([]mcp.Recorded, string, bool, <-chan struct{}) {
	events, next, hasMore, wait := a.svc.Events(cursor, limit)
	if len(events) == 0 {
		return nil, next, hasMore, wait
	}
	out := make([]mcp.Recorded, len(events))
	for i, ev := range events {
		out[i] = mcp.Recorded{
			EventID:   ev.EventID,
			EventName: ev.EventName,
			Cursor:    ev.Cursor,
			Timestamp: ev.Timestamp,
			Data:      ev.Data,
		}
	}
	return out, next, hasMore, wait
}
