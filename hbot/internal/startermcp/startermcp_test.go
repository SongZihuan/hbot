package startermcp

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectEmbedded(t *testing.T, ctx context.Context, srv contract.EmbeddedMCPServer) (*mcp.ClientSession, func()) {
	t.Helper()
	c1, c2 := net.Pipe()
	done := make(chan error, 1)
	sCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer func() { _ = c1.Close() }()
		done <- srv.ServeStream(sCtx, c1)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	_ = mcp.AddSendingCustomMethod[*listParams, *listResult](client, contract.MethodEventsList)
	_ = mcp.AddSendingCustomMethod[*pollParams, *pollResult](client, contract.MethodEventsPoll)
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

func TestNotesServerOperations(t *testing.T) {
	ctx := context.Background()
	srv, err := NewNotes(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatalf("NewNotes: %v", err)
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

func TestWorkboardServerPersistence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "workboard.json")

	srv1, err := NewWorkboard(path)
	if err != nil {
		t.Fatalf("NewWorkboard 1: %v", err)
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
	srv2, err := NewWorkboard(path)
	if err != nil {
		t.Fatalf("NewWorkboard 2: %v", err)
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

func TestClockServerWakeupAndRestartCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "clock.json")

	srv1, err := NewClock(path)
	if err != nil {
		t.Fatalf("NewClock 1: %v", err)
	}
	srv1.tickInterval = 20 * time.Millisecond
	cs1, done1 := connectEmbedded(t, ctx, srv1)

	if res, err := cs1.CallTool(ctx, &mcp.CallToolParams{Name: "schedule", Arguments: map[string]any{"after": "30ms", "reason": "check PR"}}); err != nil || res.IsError {
		t.Fatalf("schedule failed: %+v err=%v", res, err)
	}
	pr1, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs1, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: EventClockWakeup, WaitSeconds: 2},
	})
	if err != nil || len(pr1.Events) != 1 || pr1.NextCursor != "1" {
		t.Fatalf("expected 1 clock wakeup with cursor 1, got %+v err=%v", pr1, err)
	}
	done1()

	// Restart server from persisted clock.json; sequence cursor must NOT reset to 1.
	srv2, err := NewClock(path)
	if err != nil {
		t.Fatalf("NewClock 2: %v", err)
	}
	srv2.tickInterval = 20 * time.Millisecond
	cs2, done2 := connectEmbedded(t, ctx, srv2)
	defer done2()

	if res, err := cs2.CallTool(ctx, &mcp.CallToolParams{Name: "schedule", Arguments: map[string]any{"after": "20ms", "reason": "second check"}}); err != nil || res.IsError {
		t.Fatalf("schedule 2 failed: %+v err=%v", res, err)
	}
	pr2, err := mcp.CallCustomMethod[*pollParams, *pollResult](ctx, cs2, contract.MethodEventsPoll, &pollParams{
		EventPollParams: contract.EventPollParams{EventName: EventClockWakeup, Cursor: pr1.NextCursor, WaitSeconds: 2},
	})
	if err != nil || len(pr2.Events) != 1 || pr2.NextCursor != "2" || !strings.Contains(string(pr2.Events[0].Data), "second check") {
		t.Fatalf("expected monotonic cursor 2 after restart, got %+v err=%v", pr2, err)
	}
}
