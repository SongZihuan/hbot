package workboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var _ contract.EmbeddedMCPServer = (*Server)(nil)

// WorkItem represents a single tracked task on the bot's workboard.
type WorkItem struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Status       string    `json:"status"` // doing, waiting, blocked, done
	WaitingFor   string    `json:"waiting_for,omitempty"`
	NotifyTarget string    `json:"notify_target,omitempty"`
	Notes        string    `json:"notes,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type workboardState struct {
	NextSeq int64               `json:"next_seq"`
	Items   map[string]WorkItem `json:"items"`
}

// Server persists active tasks to <botDir>/workboard.json as an embedded MCP server.
type Server struct {
	path   string
	mcpSrv *mcp.Server

	mu    sync.Mutex
	state workboardState
}

type wbCreateArgs struct {
	ID           string `json:"id,omitempty" jsonschema:"Optional task ID (auto-generated if omitted)"`
	Title        string `json:"title" jsonschema:"Short task title"`
	Status       string `json:"status,omitempty" jsonschema:"Initial status: doing (default), waiting, or blocked"`
	WaitingFor   string `json:"waiting_for,omitempty" jsonschema:"External callback or condition being waited on"`
	NotifyTarget string `json:"notify_target,omitempty" jsonschema:"Target channel/recipient to notify when resolved"`
	Notes        string `json:"notes,omitempty" jsonschema:"Additional task details"`
}

type wbUpdateArgs struct {
	ID           string  `json:"id" jsonschema:"Task ID to update"`
	Title        *string `json:"title,omitempty"`
	Status       *string `json:"status,omitempty" jsonschema:"New status: doing, waiting, blocked, or done"`
	WaitingFor   *string `json:"waiting_for,omitempty"`
	NotifyTarget *string `json:"notify_target,omitempty"`
	Notes        *string `json:"notes,omitempty"`
}

type wbCompleteArgs struct {
	ID    string `json:"id" jsonschema:"Task ID to mark done"`
	Notes string `json:"notes,omitempty" jsonschema:"Optional completion note"`
}

type wbListArgs struct {
	Status string `json:"status,omitempty" jsonschema:"Filter: active (default), all, doing, waiting, blocked, or done"`
}

// New opens or creates a workboard MCP Server backed by cfg.Path.
func New(cfg Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("workboard: create dir: %w", err)
	}
	s := &Server{
		path:  cfg.Path,
		state: workboardState{Items: make(map[string]WorkItem)},
	}
	if err := s.load(); err != nil {
		return nil, err
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-workboard", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "create", Description: "Create a task card on the workboard."}, s.handleCreate)
	mcp.AddTool(srv, &mcp.Tool{Name: "update", Description: "Update an existing workboard task."}, s.handleUpdate)
	mcp.AddTool(srv, &mcp.Tool{Name: "complete", Description: "Mark a workboard task as done."}, s.handleComplete)
	mcp.AddTool(srv, &mcp.Tool{Name: "list", Description: "List workboard tasks (default filter: active)."}, s.handleList)
	s.mcpSrv = srv
	return s, nil
}

// Name implements contract.EmbeddedMCPServer.
func (s *Server) Name() string { return "workboard" }

// ServeStream implements contract.EmbeddedMCPServer.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := s.mcpSrv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (s *Server) load() error {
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

func (s *Server) saveLocked() error {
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

func (s *Server) handleCreate(_ context.Context, _ *mcp.CallToolRequest, args wbCreateArgs) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(args.Title) == "" {
		return textErr("title is required"), nil, nil
	}
	status := strings.ToLower(strings.TrimSpace(args.Status))
	if status == "" {
		status = "doing"
	}
	if !validTaskStatus(status) {
		return textErr(fmt.Sprintf("invalid status %q", status)), nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.NextSeq++
	id := strings.TrimSpace(args.ID)
	if id == "" {
		id = fmt.Sprintf("T%d", s.state.NextSeq)
	}
	now := time.Now().UTC()
	item := WorkItem{
		ID:           id,
		Title:        strings.TrimSpace(args.Title),
		Status:       status,
		WaitingFor:   strings.TrimSpace(args.WaitingFor),
		NotifyTarget: strings.TrimSpace(args.NotifyTarget),
		Notes:        args.Notes,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.state.Items[id] = item
	if err := s.saveLocked(); err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleUpdate(_ context.Context, _ *mcp.CallToolRequest, args wbUpdateArgs) (*mcp.CallToolResult, any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.state.Items[args.ID]
	if !ok {
		return textErr(fmt.Sprintf("task %q not found", args.ID)), nil, nil
	}
	if args.Title != nil {
		item.Title = strings.TrimSpace(*args.Title)
	}
	if args.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*args.Status))
		if !validTaskStatus(st) {
			return textErr(fmt.Sprintf("invalid status %q", st)), nil, nil
		}
		item.Status = st
	}
	if args.WaitingFor != nil {
		item.WaitingFor = strings.TrimSpace(*args.WaitingFor)
	}
	if args.NotifyTarget != nil {
		item.NotifyTarget = strings.TrimSpace(*args.NotifyTarget)
	}
	if args.Notes != nil {
		item.Notes = *args.Notes
	}
	item.UpdatedAt = time.Now().UTC()
	s.state.Items[item.ID] = item
	if err := s.saveLocked(); err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleComplete(_ context.Context, _ *mcp.CallToolRequest, args wbCompleteArgs) (*mcp.CallToolResult, any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.state.Items[args.ID]
	if !ok {
		return textErr(fmt.Sprintf("task %q not found", args.ID)), nil, nil
	}
	item.Status = "done"
	if args.Notes != "" {
		item.Notes = args.Notes
	}
	item.UpdatedAt = time.Now().UTC()
	s.state.Items[item.ID] = item
	if err := s.saveLocked(); err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleList(_ context.Context, _ *mcp.CallToolRequest, args wbListArgs) (*mcp.CallToolResult, any, error) {
	filter := strings.ToLower(strings.TrimSpace(args.Status))
	if filter == "" {
		filter = "active"
	}
	s.mu.Lock()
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
	s.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if len(out) == 0 {
		return textOK("[]"), nil, nil
	}
	raw, _ := json.Marshal(out)
	return textOK(string(raw)), nil, nil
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
