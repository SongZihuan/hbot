// Package clock is the facade for the alarm service and its MCP server.
package clock

import (
	"context"
	"time"

	"github.com/SongZihuan/hbot/clock/internal/mcp"
	"github.com/SongZihuan/hbot/clock/internal/service"
)

// Service stores alarms and fires them.
type Service = service.Service

// Config configures the clock service.
type Config = service.Config

// ScheduledWakeup is a persisted future alarm.
type ScheduledWakeup = service.ScheduledWakeup

// Server is the embedded clock MCP server.
type Server = mcp.Server

// ErrInvalidConfig indicates a clock Config failed validation.
var ErrInvalidConfig = service.ErrInvalidConfig

// EventClockWakeup is the SEP-3415 event emitted when a scheduled wakeup fires.
const EventClockWakeup = service.EventClockWakeup

// NewService opens the clock service.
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

func (a providerAdapter) Now() time.Time { return a.svc.Now() }

func (a providerAdapter) Schedule(id, after, at, reason, payload string) (mcp.Alarm, error) {
	alarm, err := a.svc.Schedule(id, after, at, reason, payload)
	if err != nil {
		return mcp.Alarm{}, err
	}
	return mcp.Alarm{ID: alarm.ID, FireAt: alarm.FireAt, Reason: alarm.Reason, Payload: alarm.Payload}, nil
}

func (a providerAdapter) Cancel(id string) error { return a.svc.Cancel(id) }

func (a providerAdapter) List() []mcp.Alarm {
	items := a.svc.List()
	out := make([]mcp.Alarm, len(items))
	for i, alarm := range items {
		out[i] = mcp.Alarm{ID: alarm.ID, FireAt: alarm.FireAt, Reason: alarm.Reason, Payload: alarm.Payload}
	}
	return out
}

func (a providerAdapter) Events(cursor string, limit int) ([]mcp.Fired, string, bool, <-chan struct{}) {
	events, next, hasMore, wait := a.svc.Events(cursor, limit)
	if len(events) == 0 {
		return nil, next, hasMore, wait
	}
	out := make([]mcp.Fired, len(events))
	for i, ev := range events {
		out[i] = mcp.Fired{
			EventID:   ev.EventID,
			EventName: ev.EventName,
			Cursor:    ev.Cursor,
			Timestamp: ev.Timestamp,
			Data:      ev.Data,
		}
	}
	return out, next, hasMore, wait
}
