// Package service persists alarms and fires them on a ticker.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrInvalidConfig indicates a clock Config failed validation.
var ErrInvalidConfig = errors.New("clock: invalid config")

// EventClockWakeup is the name of a fired alarm.
const EventClockWakeup = "clock.wakeup"

// Config holds pure Go configuration for the clock service.
type Config struct {
	Path         string
	TickInterval time.Duration
}

// Validate checks required fields and applies safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("%w: clock path is required", ErrInvalidConfig)
	}
	if c.TickInterval <= 0 {
		c.TickInterval = 500 * time.Millisecond
	}
	return nil
}

// ScheduledWakeup is a persisted future alarm.
type ScheduledWakeup struct {
	ID      string          `json:"id"`
	FireAt  time.Time       `json:"fire_at"`
	Reason  string          `json:"reason,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// FiredEvent is one alarm that has already fired.
// JSON field names match the on-disk clock.json history.
type FiredEvent struct {
	EventID   string          `json:"eventId"`
	EventName string          `json:"eventName,omitempty"`
	Cursor    string          `json:"cursor"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data,omitempty"`
}

type clockState struct {
	NextEventSeq uint64                     `json:"next_event_seq"`
	NextAlarmSeq uint64                     `json:"next_alarm_seq"`
	Alarms       map[string]ScheduledWakeup `json:"alarms"`
	FiredEvents  []FiredEvent               `json:"fired_events"`
}

// Service stores alarms and emits fired events.
type Service struct {
	path         string
	tickInterval time.Duration

	mu     sync.Mutex
	state  clockState
	notify chan struct{}
}

// New opens or creates the clock file at cfg.Path.
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("clock: create dir: %w", err)
	}
	s := &Service{
		path:         cfg.Path,
		tickInterval: cfg.TickInterval,
		state:        clockState{Alarms: make(map[string]ScheduledWakeup)},
		notify:       make(chan struct{}),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Run fires due alarms until ctx is cancelled.
func (s *Service) Run(ctx context.Context) {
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

// Now returns the current local time.
func (s *Service) Now() time.Time { return time.Now() }

// Schedule creates an alarm from either an RFC3339 timestamp or a Go duration.
func (s *Service) Schedule(id, after, at, reason, payload string) (ScheduledWakeup, error) {
	var fireAt time.Time
	switch {
	case strings.TrimSpace(at) != "":
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(at))
		if err != nil {
			return ScheduledWakeup{}, fmt.Errorf("invalid RFC3339 'at': %w", err)
		}
		fireAt = t.UTC()
	case strings.TrimSpace(after) != "":
		d, err := time.ParseDuration(strings.TrimSpace(after))
		if err != nil {
			return ScheduledWakeup{}, fmt.Errorf("invalid duration 'after': %w", err)
		}
		fireAt = time.Now().UTC().Add(d)
	default:
		return ScheduledWakeup{}, errors.New("either 'after' or 'at' is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.NextAlarmSeq++
	alarmID := strings.TrimSpace(id)
	if alarmID == "" {
		alarmID = fmt.Sprintf("alarm-%d", s.state.NextAlarmSeq)
	}
	var payloadRaw json.RawMessage
	if trimmed := strings.TrimSpace(payload); trimmed != "" {
		if json.Valid([]byte(trimmed)) {
			payloadRaw = json.RawMessage(trimmed)
		} else if encoded, err := json.Marshal(trimmed); err == nil {
			payloadRaw = encoded
		}
	}
	alarm := ScheduledWakeup{
		ID:      alarmID,
		FireAt:  fireAt,
		Reason:  reason,
		Payload: payloadRaw,
	}
	s.state.Alarms[alarmID] = alarm
	if err := s.saveLocked(); err != nil {
		return ScheduledWakeup{}, err
	}
	return alarm, nil
}

// Cancel removes an alarm by ID.
func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.Alarms, id)
	return s.saveLocked()
}

// List returns pending alarms ordered by fire time. The slice is non-nil.
func (s *Service) List() []ScheduledWakeup {
	s.mu.Lock()
	out := make([]ScheduledWakeup, 0, len(s.state.Alarms))
	for _, alarm := range s.state.Alarms {
		out = append(out, alarm)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FireAt.Equal(out[j].FireAt) {
			return out[i].FireAt.Before(out[j].FireAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Events returns fired alarms with a cursor greater than cursor, up to limit.
func (s *Service) Events(cursor string, limit int) (out []FiredEvent, next string, hasMore bool, wait <-chan struct{}) {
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

func (s *Service) load() error {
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

func (s *Service) saveLocked() error {
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.path, append(raw, '\n'), 0o600)
}

func (s *Service) fireDue(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var due []ScheduledWakeup
	for _, alarm := range s.state.Alarms {
		if !alarm.FireAt.After(now) {
			due = append(due, alarm)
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
	for _, alarm := range due {
		delete(s.state.Alarms, alarm.ID)
		s.state.NextEventSeq++
		cur := strconv.FormatUint(s.state.NextEventSeq, 10)
		payloadMap := map[string]any{
			"alarm_id": alarm.ID,
			"fire_at":  alarm.FireAt.UTC().Format(time.RFC3339),
			"text":     alarm.Reason,
		}
		if len(alarm.Payload) > 0 {
			var extra any
			if json.Unmarshal(alarm.Payload, &extra) == nil {
				payloadMap["payload"] = extra
			}
		}
		raw, _ := json.Marshal(payloadMap)
		s.state.FiredEvents = append(s.state.FiredEvents, FiredEvent{
			EventID:   fmt.Sprintf("clock-%d-%s", s.state.NextEventSeq, alarm.ID),
			EventName: EventClockWakeup,
			Cursor:    cur,
			Timestamp: now,
			Data:      raw,
		})
	}
	if len(s.state.FiredEvents) > 256 {
		excess := len(s.state.FiredEvents) - 256
		s.state.FiredEvents = append([]FiredEvent(nil), s.state.FiredEvents[excess:]...)
	}
	_ = s.saveLocked()
	close(s.notify)
	s.notify = make(chan struct{})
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
