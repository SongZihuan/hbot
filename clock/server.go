package clock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var _ contract.EmbeddedMCPServer = (*Server)(nil)

const (
	// EventClockWakeup is the SEP-3415 event emitted when a scheduled wakeup fires.
	EventClockWakeup = "clock.wakeup"
)

// ScheduledWakeup is a persisted future alarm created by the bot.
type ScheduledWakeup struct {
	ID      string          `json:"id"`
	FireAt  time.Time       `json:"fire_at"`
	Reason  string          `json:"reason,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type clockState struct {
	NextEventSeq uint64                     `json:"next_event_seq"`
	NextAlarmSeq uint64                     `json:"next_alarm_seq"`
	Alarms       map[string]ScheduledWakeup `json:"alarms"`
	FiredEvents  []contract.EventEnvelope   `json:"fired_events"`
}

// Server exposes current time, persistent alarms, and SEP-3415 clock.wakeup events.
type Server struct {
	path         string
	tickInterval time.Duration
	mcpSrv       *mcp.Server

	mu     sync.Mutex
	state  clockState
	notify chan struct{}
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

type clockScheduleArgs struct {
	ID      string `json:"id,omitempty" jsonschema:"Optional alarm ID"`
	After   string `json:"after,omitempty" jsonschema:"Relative Go duration (e.g. 30m, 2h, 5s)"`
	At      string `json:"at,omitempty" jsonschema:"Absolute RFC3339 timestamp"`
	Reason  string `json:"reason,omitempty" jsonschema:"Reminder reason surfaced on wakeup"`
	Payload string `json:"payload,omitempty" jsonschema:"Optional JSON string or text payload"`
}

type clockCancelArgs struct {
	ID string `json:"id" jsonschema:"Alarm ID to cancel"`
}

// New opens or creates a clock MCP Server persisted to cfg.Path.
func New(cfg Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("clock: create dir: %w", err)
	}
	s := &Server{
		path:         cfg.Path,
		tickInterval: cfg.TickInterval,
		state:        clockState{Alarms: make(map[string]ScheduledWakeup)},
		notify:       make(chan struct{}),
	}
	if err := s.load(); err != nil {
		return nil, err
	}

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

// Name implements contract.EmbeddedMCPServer.
func (s *Server) Name() string { return "clock" }

// ServeStream implements contract.EmbeddedMCPServer.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.tickLoop(runCtx)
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

func (s *Server) load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("clock: read: %w", err)
	}
	var st clockState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("clock: decode: %w", err)
	}
	if st.Alarms == nil {
		st.Alarms = make(map[string]ScheduledWakeup)
	}
	s.state = st
	return nil
}

func (s *Server) saveLocked() error {
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.path, append(raw, '\n'), 0o600)
}

func (s *Server) tickLoop(ctx context.Context) {
	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()
	for {
		s.fireDue(time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) fireDue(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var due []ScheduledWakeup
	for _, a := range s.state.Alarms {
		if !a.FireAt.After(now) {
			due = append(due, a)
		}
	}
	if len(due) == 0 {
		return
	}
	sort.Slice(due, func(i, j int) bool {
		if !due[i].FireAt.Equal(due[j].FireAt) {
			return due[i].FireAt.Before(due[j].FireAt)
		}
		return due[i].ID < due[j].ID
	})
	for _, a := range due {
		delete(s.state.Alarms, a.ID)
		s.state.NextEventSeq++
		cur := strconv.FormatUint(s.state.NextEventSeq, 10)
		payloadMap := map[string]any{
			"alarm_id": a.ID,
			"fire_at":  a.FireAt.UTC().Format(time.RFC3339),
			"text":     a.Reason,
		}
		if len(a.Payload) > 0 {
			var extra any
			if json.Unmarshal(a.Payload, &extra) == nil {
				payloadMap["payload"] = extra
			}
		}
		raw, _ := json.Marshal(payloadMap)
		s.state.FiredEvents = append(s.state.FiredEvents, contract.EventEnvelope{
			EventID:   fmt.Sprintf("clock-%d-%s", s.state.NextEventSeq, a.ID),
			EventName: EventClockWakeup,
			Cursor:    cur,
			Timestamp: now,
			Data:      raw,
		})
	}
	if len(s.state.FiredEvents) > 256 {
		excess := len(s.state.FiredEvents) - 256
		s.state.FiredEvents = append([]contract.EventEnvelope(nil), s.state.FiredEvents[excess:]...)
	}
	_ = s.saveLocked()
	close(s.notify)
	s.notify = make(chan struct{})
}

func (s *Server) handleNow(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	now := time.Now()
	return textOK(fmt.Sprintf("%s (%s)", now.Format(time.RFC3339), now.Weekday().String())), nil, nil
}

func (s *Server) handleSchedule(_ context.Context, _ *mcp.CallToolRequest, args clockScheduleArgs) (*mcp.CallToolResult, any, error) {
	var fireAt time.Time
	switch {
	case strings.TrimSpace(args.At) != "":
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(args.At))
		if err != nil {
			return textErr(fmt.Sprintf("invalid RFC3339 'at': %v", err)), nil, nil
		}
		fireAt = t.UTC()
	case strings.TrimSpace(args.After) != "":
		d, err := time.ParseDuration(strings.TrimSpace(args.After))
		if err != nil {
			return textErr(fmt.Sprintf("invalid duration 'after': %v", err)), nil, nil
		}
		fireAt = time.Now().UTC().Add(d)
	default:
		return textErr("either 'after' or 'at' is required"), nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.NextAlarmSeq++
	id := strings.TrimSpace(args.ID)
	if id == "" {
		id = fmt.Sprintf("alarm-%d", s.state.NextAlarmSeq)
	}
	var payloadRaw json.RawMessage
	if trimmed := strings.TrimSpace(args.Payload); trimmed != "" {
		if json.Valid([]byte(trimmed)) {
			payloadRaw = json.RawMessage(trimmed)
		} else {
			if encoded, err := json.Marshal(trimmed); err == nil {
				payloadRaw = encoded
			}
		}
	}
	alarm := ScheduledWakeup{
		ID:      id,
		FireAt:  fireAt,
		Reason:  args.Reason,
		Payload: payloadRaw,
	}
	s.state.Alarms[id] = alarm
	if err := s.saveLocked(); err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(alarm)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleCancel(_ context.Context, _ *mcp.CallToolRequest, args clockCancelArgs) (*mcp.CallToolResult, any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.Alarms, args.ID)
	if err := s.saveLocked(); err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(fmt.Sprintf("cancelled %s", args.ID)), nil, nil
}

func (s *Server) handleList(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	s.mu.Lock()
	out := make([]ScheduledWakeup, 0, len(s.state.Alarms))
	for _, a := range s.state.Alarms {
		out = append(out, a)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FireAt.Equal(out[j].FireAt) {
			return out[i].FireAt.Before(out[j].FireAt)
		}
		return out[i].ID < out[j].ID
	})
	raw, _ := json.Marshal(out)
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
		events, nextCursor, hasMore, waitCh := s.sliceEvents(p.Cursor, limit)
		if len(events) > 0 || waitDur == 0 || time.Now().After(deadline) {
			return &pollResult{
				EventPollResult: contract.EventPollResult{
					Events:     events,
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

func (s *Server) sliceEvents(cursor string, limit int) (out []contract.EventEnvelope, next string, hasMore bool, waitCh <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var after uint64
	if cursor != "" {
		if parsed, err := strconv.ParseUint(cursor, 10, 64); err == nil {
			after = parsed
		}
	}
	next = cursor
	for _, ev := range s.state.FiredEvents {
		evNum, err := strconv.ParseUint(ev.Cursor, 10, 64)
		if err != nil || evNum <= after {
			continue
		}
		if len(out) >= limit {
			hasMore = true
			break
		}
		out = append(out, ev)
		next = ev.Cursor
	}
	return out, next, hasMore, s.notify
}

func textOK(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func textErr(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}, IsError: true}
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
