package notes

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectEmbedded(t *testing.T, ctx context.Context, srv *Server) (*mcp.ClientSession, func()) {
	t.Helper()
	c1, c2 := net.Pipe()
	done := make(chan error, 1)
	sCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer func() { _ = c1.Close() }()
		done <- srv.ServeStream(sCtx, c1)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	cs, err := client.Connect(sCtx, &mcp.IOTransport{Reader: c2, Writer: c2}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect %s: %v", srv.Name(), err)
	}
	cleanup := func() {
		_ = cs.Close()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("ServeStream %s: %v", srv.Name(), err)
		}
	}
	return cs, cleanup
}

func extractText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestServerOperations(t *testing.T) {
	ctx := context.Background()
	svc, err := NewService(Config{Dir: filepath.Join(t.TempDir(), "memory")})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	srv, err := NewServer(svc)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cs, done := connectEmbedded(t, ctx, srv)
	defer done()

	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "write", Arguments: map[string]any{"name": "AGENTS.md", "content": "# Rules\nAlways verify."}}); err != nil || res.IsError {
		t.Fatalf("write failed: %+v err=%v", res, err)
	}
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "edit", Arguments: map[string]any{"name": "AGENTS.md", "old_text": "Always verify.", "new_text": "Always verify thoroughly."}}); err != nil || res.IsError {
		t.Fatalf("edit failed: %+v err=%v", res, err)
	}
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "append", Arguments: map[string]any{"name": "AGENTS.md", "content": "Rule 2: concise."}}); err != nil || res.IsError {
		t.Fatalf("append failed: %+v err=%v", res, err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"names": []string{"AGENTS.md"}}})
	if err != nil || res.IsError {
		t.Fatalf("read failed: %+v err=%v", res, err)
	}
	txt := extractText(res)
	if !strings.Contains(txt, "Always verify thoroughly.") || !strings.Contains(txt, "Rule 2: concise.") {
		t.Fatalf("unexpected read content: %q", txt)
	}
	sRes, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search", Arguments: map[string]any{"query": "thoroughly"}})
	if err != nil || sRes.IsError || !strings.Contains(extractText(sRes), "AGENTS.md") {
		t.Fatalf("search failed: %s err=%v", extractText(sRes), err)
	}
}
