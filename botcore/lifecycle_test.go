package botcore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/botcore/todo"
	_ "modernc.org/sqlite"
)

type streamExitMCPServer struct {
	*loopMockMCPServer
	exited chan struct{}
}

func (s *streamExitMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	defer close(s.exited)
	return s.loopMockMCPServer.ServeStream(ctx, rw)
}

func TestInstanceStartCtxDetachedFromRuntime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	var sawAfterCancel atomic.Bool
	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "after-start-ctx-cancel") {
				sawAfterCancel.Store(true)
				var tcs []map[string]any
				for i, id := range extractTodoIDs(m.Content) {
					arg, _ := json.Marshal(map[string]string{"id": id})
					tcs = append(tcs, chatToolCall(fmt.Sprintf("c-%d", i), todo.ToolComplete, string(arg)))
				}
				return 0, chatToolResp(1, "", tcs)
			}
		}
		return 0, chatTextResp(1, "noop")
	})

	imMock := newLoopMockMCPServer(t, "im", "msg")
	inst, err := botcore.New(botcore.Config{
		BotID:        "b-detach",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	t.Cleanup(func() {
		if err := inst.Close(); err != nil {
			t.Errorf("inst.Close: %v", err)
		}
	})

	startCtx, cancelStart := context.WithCancel(context.Background())
	if err := inst.Start(startCtx); err != nil {
		t.Fatalf("inst.Start: %v", err)
	}
	// Start 返回后立即取消启动期 ctx，不应影响实例主循环与 MCP 会话继续处理新事件。
	cancelStart()

	imMock.push("e-after", "msg", "1", "after-start-ctx-cancel")
	waitUntil(t, 3*time.Second, "等待取消 startCtx 后事件仍被正常处理并完成", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return sawAfterCancel.Load() && ok && n == 0
	})
	if err := inst.Close(); err != nil {
		t.Fatalf("inst.Close: %v", err)
	}
}

func TestInstanceStartCloseSemantics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv := newChatLLMServer(t, func(_ *http.Request, _ chatReq) (int, map[string]any) {
		return 0, chatTextResp(1, "ok")
	})

	inst, err := botcore.New(botcore.Config{
		BotID:        "b-idem",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	})
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if err := inst.Start(context.Background()); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if err := inst.Start(context.Background()); err != nil {
		t.Fatalf("repeated Start should return nil, got: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("repeated Close should return nil, got: %v", err)
	}
	if err := inst.Start(context.Background()); !errors.Is(err, botcore.ErrClosed) {
		t.Fatalf("Start after Close should return ErrClosed, got: %v", err)
	}
}

func TestInstanceStartRollbackOnRecoverError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv := newChatLLMServer(t, func(_ *http.Request, _ chatReq) (int, map[string]any) {
		return 0, chatTextResp(1, "ok")
	})

	imMock := &streamExitMCPServer{
		loopMockMCPServer: newLoopMockMCPServer(t, "im", "msg"),
		exited:            make(chan struct{}),
	}
	inst, err := botcore.New(botcore.Config{
		BotID:        "b-rollback",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE todos`); err != nil {
		_ = db.Close()
		t.Fatalf("DROP TABLE todos: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	err = inst.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "load pending todos") {
		t.Fatalf("expected startup load error, got %v", err)
	}
	select {
	case <-imMock.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("expected embedded MCP server stopped after Start rollback")
	}
	if err := inst.Close(); err != nil {
		t.Fatalf("Close after failed Start should return nil, got %v", err)
	}
}
