// Package mcp adapts a Provider as an embedded workboard MCP server.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Item is one task card returned to a tool caller.
type Item struct {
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
	ID           string `json:"id,omitempty" jsonschema:"Optional task ID (auto-generated if omitted)"`
	Title        string `json:"title" jsonschema:"Short task title"`
	Status       string `json:"status,omitempty" jsonschema:"Initial status: doing (default), waiting, or blocked"`
	WaitingFor   string `json:"waiting_for,omitempty" jsonschema:"External callback or condition being waited on"`
	NotifyTarget string `json:"notify_target,omitempty" jsonschema:"Target channel/recipient to notify when resolved"`
	Notes        string `json:"notes,omitempty" jsonschema:"Additional task details"`
}

// UpdateInput patches an existing task. Nil fields are left unchanged.
type UpdateInput struct {
	ID           string  `json:"id" jsonschema:"Task ID to update"`
	Title        *string `json:"title,omitempty"`
	Status       *string `json:"status,omitempty" jsonschema:"New status: doing, waiting, blocked, or done"`
	WaitingFor   *string `json:"waiting_for,omitempty"`
	NotifyTarget *string `json:"notify_target,omitempty"`
	Notes        *string `json:"notes,omitempty"`
}

// Provider is the workboard capability used by the MCP tools.
type Provider interface {
	Create(in CreateInput) (Item, error)
	Update(in UpdateInput) (Item, error)
	Complete(id, notes string) (Item, error)
	List(status string) ([]Item, error)
}

// Server exposes Provider as a standard embedded MCP server.
type Server struct {
	provider Provider
	mcpSrv   *mcp.Server
}

type completeArgs struct {
	ID    string `json:"id" jsonschema:"Task ID to mark done"`
	Notes string `json:"notes,omitempty" jsonschema:"Optional completion note"`
}

type listArgs struct {
	Status string `json:"status,omitempty" jsonschema:"Filter: active (default), all, doing, waiting, blocked, or done"`
}

// New registers the workboard tools on p.
func New(p Provider) (*Server, error) {
	if p == nil {
		return nil, fmt.Errorf("workboard: provider is required")
	}
	s := &Server{provider: p}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-workboard", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "create", Description: "Create a task card on the workboard."}, s.handleCreate)
	mcp.AddTool(srv, &mcp.Tool{Name: "update", Description: "Update an existing workboard task."}, s.handleUpdate)
	mcp.AddTool(srv, &mcp.Tool{Name: "complete", Description: "Mark a workboard task as done."}, s.handleComplete)
	mcp.AddTool(srv, &mcp.Tool{Name: "list", Description: "List workboard tasks (default filter: active)."}, s.handleList)
	s.mcpSrv = srv
	return s, nil
}

// Name returns the MCP server identifier.
func (s *Server) Name() string { return "workboard" }

// ServeStream serves the workboard MCP server over rw until ctx is cancelled.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := s.mcpSrv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (s *Server) handleCreate(_ context.Context, _ *mcp.CallToolRequest, args CreateInput) (*mcp.CallToolResult, any, error) {
	item, err := s.provider.Create(args)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleUpdate(_ context.Context, _ *mcp.CallToolRequest, args UpdateInput) (*mcp.CallToolResult, any, error) {
	item, err := s.provider.Update(args)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleComplete(_ context.Context, _ *mcp.CallToolRequest, args completeArgs) (*mcp.CallToolResult, any, error) {
	item, err := s.provider.Complete(args.ID, args.Notes)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(item)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleList(_ context.Context, _ *mcp.CallToolRequest, args listArgs) (*mcp.CallToolResult, any, error) {
	items, err := s.provider.List(args.Status)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	if len(items) == 0 {
		return textOK("[]"), nil, nil
	}
	raw, _ := json.Marshal(items)
	return textOK(string(raw)), nil, nil
}

func textOK(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func textErr(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}, IsError: true}
}
