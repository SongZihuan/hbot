// Package mcp adapts a Provider as an embedded notes MCP server.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hit is one keyword search match returned to a tool caller.
type Hit struct {
	Name    string `json:"name"`
	Score   int    `json:"score"`
	Content string `json:"content"`
}

// Provider is the notes capability used by the MCP tools.
type Provider interface {
	Read(name string, names []string) (string, error)
	Write(name, content string) (string, error)
	Edit(name, oldText, newText string) (string, error)
	Append(name, content string) (string, error)
	Search(query string, limit int) ([]Hit, error)
	List() ([]string, error)
	Delete(name string) (string, error)
}

// Server exposes Provider as a standard embedded MCP server.
type Server struct {
	provider Provider
	mcpSrv   *mcp.Server
}

type readArgs struct {
	Name  string   `json:"name,omitempty" jsonschema:"Single document name to read (e.g. AGENTS.md)"`
	Names []string `json:"names,omitempty" jsonschema:"Multiple document names to read in order"`
}

type writeArgs struct {
	Name    string `json:"name" jsonschema:"Document name (e.g. AGENTS.md or prefs.md)"`
	Content string `json:"content" jsonschema:"Full document content"`
}

type editArgs struct {
	Name    string `json:"name" jsonschema:"Document name"`
	OldText string `json:"old_text" jsonschema:"Exact existing substring to replace"`
	NewText string `json:"new_text" jsonschema:"Replacement text"`
}

type appendArgs struct {
	Name    string `json:"name" jsonschema:"Document name"`
	Content string `json:"content" jsonschema:"Text to append to the document"`
}

type searchArgs struct {
	Query string `json:"query" jsonschema:"Space-separated keywords to search for"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of matching notes to return (default 5)"`
}

type deleteArgs struct {
	Name string `json:"name" jsonschema:"Document name to delete"`
}

// New registers the notes tools on p.
func New(p Provider) (*Server, error) {
	if p == nil {
		return nil, fmt.Errorf("notes: provider is required")
	}
	s := &Server{provider: p}
	srv := mcp.NewServer(&mcp.Implementation{Name: "hbot-notes", Version: "0.1.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read",
		Description: "Read the exact full content of one or more named Markdown notes (e.g. AGENTS.md).",
	}, s.handleRead)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "write",
		Description: "Create or overwrite a named Markdown note.",
	}, s.handleWrite)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "edit",
		Description: "Replace an exact text snippet inside an existing named Markdown note.",
	}, s.handleEdit)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "append",
		Description: "Append text to the end of a named Markdown note (creating it if missing).",
	}, s.handleAppend)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search",
		Description: "Search Markdown notes by keyword.",
	}, s.handleSearch)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list",
		Description: "List all available note filenames.",
	}, s.handleList)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delete",
		Description: "Delete a named Markdown note.",
	}, s.handleDelete)
	s.mcpSrv = srv
	return s, nil
}

// Name returns the MCP server identifier.
func (s *Server) Name() string { return "notes" }

// ServeStream serves the notes MCP server over rw until ctx is cancelled.
func (s *Server) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := s.mcpSrv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (s *Server) handleRead(_ context.Context, _ *mcp.CallToolRequest, args readArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.provider.Read(args.Name, args.Names)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(text), nil, nil
}

func (s *Server) handleWrite(_ context.Context, _ *mcp.CallToolRequest, args writeArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.provider.Write(args.Name, args.Content)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(text), nil, nil
}

func (s *Server) handleEdit(_ context.Context, _ *mcp.CallToolRequest, args editArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.provider.Edit(args.Name, args.OldText, args.NewText)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(text), nil, nil
}

func (s *Server) handleAppend(_ context.Context, _ *mcp.CallToolRequest, args appendArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.provider.Append(args.Name, args.Content)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(text), nil, nil
}

func (s *Server) handleSearch(_ context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, any, error) {
	hits, err := s.provider.Search(args.Query, args.Limit)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(hits)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleList(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	names, err := s.provider.List()
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	raw, _ := json.Marshal(names)
	return textOK(string(raw)), nil, nil
}

func (s *Server) handleDelete(_ context.Context, _ *mcp.CallToolRequest, args deleteArgs) (*mcp.CallToolResult, any, error) {
	text, err := s.provider.Delete(args.Name)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	return textOK(text), nil, nil
}

func textOK(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func textErr(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}, IsError: true}
}
