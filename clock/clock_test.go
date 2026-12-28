package clock

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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

func openServer(t *testing.T, cfg Config) (*Server, error) {
	t.Helper()
	svc, err := NewService(cfg)
	if err != nil {
		return nil, err
	}
	return NewServer(svc)
}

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

func TestServerWakeupAndRestartCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "clock.json")

	srv1, err := openServer(t, Config{Path: path, TickInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("open 1: %v", err)
	}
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
	srv2, err := openServer(t, Config{Path: path, TickInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("open 2: %v", err)
	}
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
