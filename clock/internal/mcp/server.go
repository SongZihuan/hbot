// Package mcp adapts a Provider as an embedded clock MCP server.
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

// EventClockWakeup is the SEP-3415 event emitted when a scheduled wakeup fires.
const EventClockWakeup = "clock.wakeup"

// Alarm is a pending wakeup returned to a tool caller.
type Alarm struct {
	ID      string          `json:"id"`
	FireAt  time.Time       `json:"fire_at"`
	Reason  string          `json:"reason,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Fired is one wakeup the service has already emitted.
type Fired struct {
	EventID   string
	EventName string
	Cursor    string
	Timestamp time.Time
	Data      json.RawMessage
}

// Provider is the clock capability used by the MCP tools and event poll.
type Provider interface {
	Run(ctx context.Context)
	Now() time.Time
	Schedule(id, after, at, reason, payload string) (Alarm, error)
	Cancel(id string) error
	List() []Alarm
	Events(cursor string, limit int) (events []Fired, next string, hasMore bool, wait <-chan struct{})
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

type scheduleArgs struct {
	ID      string `json:"id,omitempty" jsonschema:"Optional alarm ID"`
	After   string `json:"after,omitempty" jsonschema:"Relative Go duration (e.g. 30m, 2h, 5s)"`
	At      string `json:"at,omitempty" jsonschema:"Absolute RFC3339 timestamp"`
	Reason  string `json:"reason,omitempty" jsonschema:"Reminder reason surfaced on wakeup"`
	Payload string `json:"payload,omitempty" jsonschema:"Optional JSON string or text payload"`
}

type cancelArgs struct {
	ID string `json:"id" jsonschema:"Alarm ID to cancel"`
}

// New registers clock tools and SEP-3415 event methods on p.
func New(p Provider) (*Server, error) {
	if p == nil {
		return nil, fmt.Errorf("clock: provider is required")
	}
	s := &Server{provider: p}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-clock", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "now", Description: "Return the current local/UTC timestamp."}, s.handleNow)
	mcp.AddTool(srv, &mcp.Tool{Name: "schedule", Description: "Schedule a future wakeup event (provide after duration or at RFC3339)."}, s.handleSchedule)
	mcp.AddTool(srv, &mcp.Tool{Name: "cancel", Description: "Cancel a scheduled wakeup alarm by ID."}, s.handleCancel)
	mcp.AddTool(srv, &mcp.Tool{Name: "list", Description: "List all pending scheduled wakeup alarms."}, s.handleList)
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsList, s.handleEventsList); err != nil {
		return nil, fmt.Errorf("clock: register %s: %w", contract.MethodEventsList, err)
	}
	if err := mcp.AddReceivingCustomMethod(srv, contract.MethodEventsPoll, s.handleEventsPoll); err != nil {
		return nil, fmt.Errorf("clock: register %s: %w", contract.MethodEventsPoll, err)
	}
	s.mcpSrv = srv
	return s, nil
}

// Name returns the MCP server identifier.
func (s *Server) Name() string { return "clock" }

// ServeStream serves the clock MCP server and runs the alarm ticker until ctx is cancelled.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.provider.Run(runCtx)
	}()

	ss, err := s.mcpSrv.Connect(runCtx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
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

func (s *Server) handleNow(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	now := s.provider.Now()
	return textOK(fmt.Sprintf("%s (%s)", now.Format(time.RFC3339), now.Weekday().String())), nil, nil
}

func (s *Server) handleSchedule(_ context.Context, _ *mcp.CallToolRequest, args scheduleArgs) (*mcp.CallToolResult, any, error) {
	alarm, err := s.provider.Schedule(args.ID, args.After, args.At, args.Reason, args.Payload)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(alarm)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleCancel(_ context.Context, _ *mcp.CallToolRequest, args cancelArgs) (*mcp.CallToolResult, any, error) {
	if err := s.provider.Cancel(args.ID); err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(fmt.Sprintf("cancelled %s", args.ID)), nil, nil
}

func (s *Server) handleList(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	raw, _ := json.Marshal(s.provider.List())
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleEventsList(_ context.Context, _ *mcp.ServerSession, _ *listParams) (*listResult, error) {
	return &listResult{
		EventListResult: contract.EventListResult{
			Events: []contract.EventDef{
				{
					Name:          EventClockWakeup,
					Description:   "Scheduled wakeup alarm fired",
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
			return &pollResult{EventPollResult: contract.EventPollResult{NextCursor: nextCursor}}, nil
		}
		timer := time.NewTimer(rem)
		select {
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
			return &pollResult{EventPollResult: contract.EventPollResult{NextCursor: nextCursor}}, nil
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
}

func toEnvelopes(events []Fired) []contract.EventEnvelope {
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

func textOK(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func textErr(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}, IsError: true}
}
