package botcore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/botcore/store"
	"github.com/SongZihuan/hbot/botcore/todo"
	_ "modernc.org/sqlite"
)

type streamExitMCPServer struct {
	*loopMockMCPServer
	entered atomic.Bool
	exited  chan struct{}
}

func (s *streamExitMCPServer) ServeStream(ctx context.Context, rw io.ReadWriteCloser) error {
	s.entered.Store(true)
	defer close(s.exited)
	return s.loopMockMCPServer.ServeStream(ctx, rw)
}

func TestInstanceNewHasNoSideEffects(t *testing.T) {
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
		BotID:        "b-pure",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("os.ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected New to create no files or dirs, got %v", entries)
	}
	if imMock.entered.Load() {
		t.Fatal("expected New not to connect embedded MCP server")
	}
	select {
	case <-inst.Ready():
		t.Fatal("expected Ready channel open before Serve")
	default:
	}
}

func TestInstanceServeReadyCancelAndSingleUse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	var sawMsg atomic.Bool
	srv := newChatLLMServer(t, func(_ *http.Request, req chatReq) (int, map[string]any) {
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "hello-serve") {
				sawMsg.Store(true)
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

	imMock := &streamExitMCPServer{
		loopMockMCPServer: newLoopMockMCPServer(t, "im", "msg"),
		exited:            make(chan struct{}),
	}
	inst, err := botcore.New(botcore.Config{
		BotID:        "b-serve",
		DataDir:      dir,
		PollInterval: 15 * time.Millisecond,
		PollWaitSec:  1,
		LLM:          newTestLLMConfig(srv),
	}, botcore.WithEmbeddedMCP("im", imMock))
	if err != nil {
		t.Fatalf("botcore.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- inst.Serve(ctx)
	}()

	select {
	case <-inst.Ready():
	case err := <-errCh:
		cancel()
		t.Fatalf("Serve exited before Ready: %v", err)
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for Ready")
	}

	if err := inst.Serve(context.Background()); err == nil {
		t.Fatal("expected second Serve call to return error")
	}

	imMock.push("e-serve", "msg", "1", "hello-serve")
	waitUntil(t, 3*time.Second, "等待 Serve 就绪后事件被正常处理并完成", func() bool {
		n, ok := countPendingTodosInDB(dir)
		return sawMsg.Load() && ok && n == 0
	})

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve after cancel should return nil, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Serve to return after cancel")
	}
	select {
	case <-imMock.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("expected embedded MCP server exited after Serve cancel")
	}

	// 已取消的 ctx 传入 Serve 应立即返回且不产生副作用。
	canceledDir := t.TempDir()
	canceledInst, err := botcore.New(botcore.Config{
		BotID:   "b-canceled",
		DataDir: canceledDir,
		LLM:     newTestLLMConfig(srv),
	})
	if err != nil {
		t.Fatalf("botcore.New canceled: %v", err)
	}
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := canceledInst.Serve(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if entries, err := os.ReadDir(canceledDir); err != nil || len(entries) != 0 {
		t.Fatalf("expected canceled Serve to leave DataDir empty, entries=%v err=%v", entries, err)
	}
	select {
	case <-canceledInst.Ready():
		t.Fatal("expected Ready channel open when Serve canceled before start")
	default:
	}
}

func TestInstanceServeRollbackOnRecoverError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open("b-rollback", dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}

	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	// 保留索引所需列但删去业务列：让 initSchema 通过，并在启动期 load pending todos 时稳定失败。
	if _, err := db.Exec(`DROP TABLE todos; CREATE TABLE todos (seq INTEGER, source TEXT, event_id TEXT, status TEXT)`); err != nil {
		_ = db.Close()
		t.Fatalf("corrupt todos table: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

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

	err = inst.Serve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "load pending todos") {
		t.Fatalf("expected startup load error, got %v", err)
	}
	select {
	case <-inst.Ready():
		t.Fatal("expected Ready channel open after failed Serve")
	default:
	}
	select {
	case <-imMock.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("expected embedded MCP server stopped after Serve rollback")
	}
	reopen, err := store.Open("b-rollback", dir)
	if err != nil {
		t.Fatalf("expected state.db released cleanly, reopen failed: %v", err)
	}
	if err := reopen.Close(); err != nil {
		t.Fatalf("reopen.Close: %v", err)
	}
}
