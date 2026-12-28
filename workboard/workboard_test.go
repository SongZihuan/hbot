package workboard

import (
	"context"
	"encoding/json"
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

func openServer(t *testing.T, cfg Config) (*Server, error) {
	t.Helper()
	svc, err := NewService(cfg)
	if err != nil {
		return nil, err
	}
	return NewServer(svc)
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

func TestServerPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workboard.json")

	srv1, err := openServer(t, Config{Path: path})
	if err != nil {
		t.Fatalf("open 1: %v", err)
	}
	cs1, done1 := connectEmbedded(t, ctx, srv1)
	cRes, err := cs1.CallTool(ctx, &mcp.CallToolParams{Name: "create", Arguments: map[string]any{"title": "Submit PR #12", "notify_target": "tg:1001"}})
	if err != nil || cRes.IsError {
		t.Fatalf("create failed: %+v err=%v", cRes, err)
	}
	var created WorkItem
	if err := json.Unmarshal([]byte(extractText(cRes)), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	done1()

	// Reopen and verify task persisted.
	srv2, err := openServer(t, Config{Path: path})
	if err != nil {
		t.Fatalf("open 2: %v", err)
	}
	cs2, done2 := connectEmbedded(t, ctx, srv2)
	defer done2()

	lRes, err := cs2.CallTool(ctx, &mcp.CallToolParams{Name: "list", Arguments: map[string]any{"status": "active"}})
	if err != nil || lRes.IsError || !strings.Contains(extractText(lRes), "Submit PR #12") {
		t.Fatalf("expected persisted task, got %s err=%v", extractText(lRes), err)
	}
	if res, err := cs2.CallTool(ctx, &mcp.CallToolParams{Name: "complete", Arguments: map[string]any{"id": created.ID}}); err != nil || res.IsError {
		t.Fatalf("complete failed: %+v err=%v", res, err)
	}
	lRes2, _ := cs2.CallTool(ctx, &mcp.CallToolParams{Name: "list", Arguments: map[string]any{"status": "active"}})
	if strings.TrimSpace(extractText(lRes2)) != "[]" {
		t.Fatalf("expected empty active list after complete, got %s", extractText(lRes2))
	}
}
