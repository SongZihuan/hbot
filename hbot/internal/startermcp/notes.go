package startermcp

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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NotesServer exposes a bot's Markdown notes directory (<botDir>/memory/)
// as a standard embedded MCP server supporting both exact read/edit (e.g. AGENTS.md)
// and keyword search.
type NotesServer struct {
	dir    string
	mcpSrv *mcp.Server
}

type notesReadArgs struct {
	Name  string   `json:"name,omitempty" jsonschema:"Single document name to read (e.g. AGENTS.md)"`
	Names []string `json:"names,omitempty" jsonschema:"Multiple document names to read in order"`
}

type notesWriteArgs struct {
	Name    string `json:"name" jsonschema:"Document name (e.g. AGENTS.md or prefs.md)"`
	Content string `json:"content" jsonschema:"Full document content"`
}

type notesEditArgs struct {
	Name    string `json:"name" jsonschema:"Document name"`
	OldText string `json:"old_text" jsonschema:"Exact existing substring to replace"`
	NewText string `json:"new_text" jsonschema:"Replacement text"`
}

type notesAppendArgs struct {
	Name    string `json:"name" jsonschema:"Document name"`
	Content string `json:"content" jsonschema:"Text to append to the document"`
}

type notesSearchArgs struct {
	Query string `json:"query" jsonschema:"Space-separated keywords to search for"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of matching notes to return (default 5)"`
}

type notesDeleteArgs struct {
	Name string `json:"name" jsonschema:"Document name to delete"`
}

// NewNotes creates a NotesServer rooted at dir (created with 0700 if missing).
func NewNotes(dir string) (*NotesServer, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("startermcp/notes: dir is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("startermcp/notes: create dir: %w", err)
	}
	s := &NotesServer{dir: dir}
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

// Name implements contract.EmbeddedMCPServer.
func (s *NotesServer) Name() string { return "notes" }

// ServeStream implements contract.EmbeddedMCPServer.
func (s *NotesServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	ss, err := s.mcpSrv.Connect(ctx, &mcp.IOTransport{Reader: rw, Writer: rw}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = ss.Close() }()
	<-ctx.Done()
	return nil
}

func (s *NotesServer) resolvePath(name string) (string, string, error) {
	cleaned := strings.TrimSpace(name)
	if cleaned == "" || strings.ContainsAny(cleaned, `/\`) || strings.Contains(cleaned, "..") {
		return "", "", fmt.Errorf("invalid note name %q", name)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".md") {
		cleaned += ".md"
	}
	full := filepath.Join(s.dir, cleaned)
	base := filepath.Clean(s.dir)
	if !strings.HasPrefix(full, base+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("note path escapes directory: %q", name)
	}
	return cleaned, full, nil
}

func (s *NotesServer) handleRead(_ context.Context, _ *mcp.CallToolRequest, args notesReadArgs) (*mcp.CallToolResult, any, error) {
	names := make([]string, 0, len(args.Names)+1)
	if strings.TrimSpace(args.Name) != "" {
		names = append(names, args.Name)
	}
	names = append(names, args.Names...)
	if len(names) == 0 {
		return textErr("name or names is required"), nil, nil
	}

	var sections []string
	for _, raw := range names {
		norm, path, err := s.resolvePath(raw)
		if err != nil {
			return textErr(err.Error()), nil, nil
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return textErr(fmt.Sprintf("read %s: %v", norm, err)), nil, nil
		}
		if len(names) == 1 {
			sections = append(sections, strings.TrimSpace(string(data)))
		} else {
			sections = append(sections, fmt.Sprintf("## %s\n%s", norm, strings.TrimSpace(string(data))))
		}
	}
	return textOK(strings.Join(sections, "\n\n")), nil, nil
}

func (s *NotesServer) handleWrite(_ context.Context, _ *mcp.CallToolRequest, args notesWriteArgs) (*mcp.CallToolResult, any, error) {
	norm, path, err := s.resolvePath(args.Name)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	if err := atomicWriteFile(path, []byte(args.Content), 0o600); err != nil {
		return textErr(fmt.Sprintf("write %s: %v", norm, err)), nil, nil
	}
	return textOK(fmt.Sprintf("wrote %s (%d bytes)", norm, len(args.Content))), nil, nil
}

func (s *NotesServer) handleEdit(_ context.Context, _ *mcp.CallToolRequest, args notesEditArgs) (*mcp.CallToolResult, any, error) {
	norm, path, err := s.resolvePath(args.Name)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	if args.OldText == "" {
		return textErr("old_text is required"), nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return textErr(fmt.Sprintf("read %s: %v", norm, err)), nil, nil
	}
	orig := string(data)
	if !strings.Contains(orig, args.OldText) {
		return textErr(fmt.Sprintf("old_text not found in %s", norm)), nil, nil
	}
	updated := strings.Replace(orig, args.OldText, args.NewText, 1)
	if err := atomicWriteFile(path, []byte(updated), 0o600); err != nil {
		return textErr(fmt.Sprintf("write %s: %v", norm, err)), nil, nil
	}
	return textOK(fmt.Sprintf("edited %s", norm)), nil, nil
}

func (s *NotesServer) handleAppend(_ context.Context, _ *mcp.CallToolRequest, args notesAppendArgs) (*mcp.CallToolResult, any, error) {
	norm, path, err := s.resolvePath(args.Name)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return textErr(fmt.Sprintf("read %s: %v", norm, err)), nil, nil
	}
	var next string
	if len(existing) == 0 {
		next = args.Content
	} else {
		base := strings.TrimRight(string(existing), "\n")
		next = base + "\n\n" + args.Content
	}
	if !strings.HasSuffix(next, "\n") {
		next += "\n"
	}
	if err := atomicWriteFile(path, []byte(next), 0o600); err != nil {
		return textErr(fmt.Sprintf("append %s: %v", norm, err)), nil, nil
	}
	return textOK(fmt.Sprintf("appended to %s", norm)), nil, nil
}

func (s *NotesServer) handleSearch(_ context.Context, _ *mcp.CallToolRequest, args notesSearchArgs) (*mcp.CallToolResult, any, error) {
	terms := strings.Fields(strings.ToLower(args.Query))
	if len(terms) == 0 {
		return textOK("[]"), nil, nil
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 5
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	type hit struct {
		Name    string `json:"name"`
		Score   int    `json:"score"`
		Content string `json:"content"`
	}
	var hits []hit
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		content := string(data)
		hay := strings.ToLower(e.Name() + "\n" + content)
		score := 0
		for _, term := range terms {
			if strings.Contains(hay, term) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, hit{
				Name:    e.Name(),
				Score:   score,
				Content: strings.TrimSpace(content),
			})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Name < hits[j].Name
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	raw, _ := json.Marshal(hits)
	return textOK(string(raw)), nil, nil
}

func (s *NotesServer) handleList(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	raw, _ := json.Marshal(names)
	return textOK(string(raw)), nil, nil
}

func (s *NotesServer) handleDelete(_ context.Context, _ *mcp.CallToolRequest, args notesDeleteArgs) (*mcp.CallToolResult, any, error) {
	norm, path, err := s.resolvePath(args.Name)
	if err != nil {
		return textErr(err.Error()), nil, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return textErr(fmt.Sprintf("delete %s: %v", norm, err)), nil, nil
	}
	return textOK(fmt.Sprintf("deleted %s", norm)), nil, nil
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
