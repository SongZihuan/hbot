// Package service persists a bot's workboard task cards.
package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrInvalidConfig indicates a workboard Config failed validation.
var ErrInvalidConfig = errors.New("workboard: invalid config")

// Config holds pure Go configuration for the workboard service.
type Config struct {
	Path string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("%w: workboard path is required", ErrInvalidConfig)
	}
	return nil
}

// WorkItem is one tracked task.
type WorkItem struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Status       string    `json:"status"`
	WaitingFor   string    `json:"waiting_for,omitempty"`
	NotifyTarget string    `json:"notify_target,omitempty"`
	Notes        string    `json:"notes,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateInput is the payload for a new task.
type CreateInput struct {
	ID           string
	Title        string
	Status       string
	WaitingFor   string
	NotifyTarget string
	Notes        string
}

// UpdateInput patches an existing task. Nil fields are left unchanged.
type UpdateInput struct {
	ID           string
	Title        *string
	Status       *string
	WaitingFor   *string
	NotifyTarget *string
	Notes        *string
}

type workboardState struct {
	NextSeq int64               `json:"next_seq"`
	Items   map[string]WorkItem `json:"items"`
}

// Service persists tasks to a single JSON file.
type Service struct {
	path string

	mu    sync.Mutex
	state workboardState
}

// New opens or creates the workboard file at cfg.Path.
func New(cfg Config) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("workboard: create dir: %w", err)
	}
	s := &Service{
		path:  cfg.Path,
		state: workboardState{Items: make(map[string]WorkItem)},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Create stores a new task. Status defaults to doing.
func (s *Service) Create(in CreateInput) (WorkItem, error) {
	if strings.TrimSpace(in.Title) == "" {
		return WorkItem{}, errors.New("title is required")
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = "doing"
	}
	if !validTaskStatus(status) {
		return WorkItem{}, fmt.Errorf("invalid status %q", status)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.NextSeq++
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = fmt.Sprintf("T%d", s.state.NextSeq)
	}
	now := time.Now().UTC()
	item := WorkItem{
		ID:           id,
		Title:        strings.TrimSpace(in.Title),
		Status:       status,
		WaitingFor:   strings.TrimSpace(in.WaitingFor),
		NotifyTarget: strings.TrimSpace(in.NotifyTarget),
		Notes:        in.Notes,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.state.Items[id] = item
	if err := s.saveLocked(); err != nil {
		return WorkItem{}, err
	}
	return item, nil
}

// Update patches a task by ID.
func (s *Service) Update(in UpdateInput) (WorkItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.state.Items[in.ID]
	if !ok {
		return WorkItem{}, fmt.Errorf("task %q not found", in.ID)
	}
	if in.Title != nil {
		item.Title = strings.TrimSpace(*in.Title)
	}
	if in.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*in.Status))
		if !validTaskStatus(st) {
			return WorkItem{}, fmt.Errorf("invalid status %q", st)
		}
		item.Status = st
	}
	if in.WaitingFor != nil {
		item.WaitingFor = strings.TrimSpace(*in.WaitingFor)
	}
	if in.NotifyTarget != nil {
		item.NotifyTarget = strings.TrimSpace(*in.NotifyTarget)
	}
	if in.Notes != nil {
		item.Notes = *in.Notes
	}
	item.UpdatedAt = time.Now().UTC()
	s.state.Items[item.ID] = item
	if err := s.saveLocked(); err != nil {
		return WorkItem{}, err
	}
	return item, nil
}

// Complete marks a task done.
func (s *Service) Complete(id, notes string) (WorkItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.state.Items[id]
	if !ok {
		return WorkItem{}, fmt.Errorf("task %q not found", id)
	}
	item.Status = "done"
	if notes != "" {
		item.Notes = notes
	}
	item.UpdatedAt = time.Now().UTC()
	s.state.Items[item.ID] = item
	if err := s.saveLocked(); err != nil {
		return WorkItem{}, err
	}
	return item, nil
}

// List returns tasks matching status. The status filter defaults to active,
// which excludes done tasks. An empty result is a nil slice.
func (s *Service) List(status string) ([]WorkItem, error) {
	filter := strings.ToLower(strings.TrimSpace(status))
	if filter == "" {
		filter = "active"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []WorkItem
	for _, item := range s.state.Items {
		switch filter {
		case "all":
			out = append(out, item)
		case "active":
			if item.Status != "done" {
				out = append(out, item)
			}
		default:
			if item.Status == filter {
				out = append(out, item)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Service) load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workboard: read: %w", err)
	}
	var st workboardState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("workboard: decode: %w", err)
	}
	if st.Items == nil {
		st.Items = make(map[string]WorkItem)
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

func validTaskStatus(st string) bool {
	switch st {
	case "doing", "waiting", "blocked", "done":
		return true
	default:
		return false
	}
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
