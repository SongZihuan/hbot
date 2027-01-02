package app

// 说明：本测试需要临时调短包内私有变量 supervisorStopTimeout，
// 以验证超过停机超时阈值后控制锁仍持续持有且仅输出一条警告日志；
// 为避免新增对外配置项或导出测试钩子，因此放在内部测试文件中。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/gofrs/flock"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestShutdownHoldsControlLockUntilBotLockReleased(t *testing.T) {
	var (
		mu                  sync.Mutex
		ready, closing, rel chan struct{}
	)
	closeCh := func(chp *chan struct{}) {
		mu.Lock()
		defer mu.Unlock()
		if *chp != nil {
			close(*chp)
			*chp = nil
		}
	}
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			closeCh(&closing)
			mu.Lock()
			waitRel := rel
			mu.Unlock()
			if waitRel != nil {
				select {
				case <-waitRel:
				case <-r.Context().Done():
				}
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodPost:
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch req.Method {
			case "initialize":
				w.Header().Set("Mcp-Session-Id", "s1")
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"hold","version":"0.1.0"}}}`, req.ID)
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, req.ID)
			default:
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, req.ID)
				if req.Method == "events/list" {
					closeCh(&ready)
				}
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(mcpSrv.Close)

	origTimeout := supervisorStopTimeout
	t.Cleanup(func() { supervisorStopTimeout = origTimeout })

	cases := []struct {
		name              string
		timeout, holdWait time.Duration
		wantWarn          bool
	}{
		{"normal", 5 * time.Second, 80 * time.Millisecond, false},
		{"exceed_supervisor_timeout", 120 * time.Millisecond, 260 * time.Millisecond, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			waitCh := func(ch <-chan struct{}, label string) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatalf("timed out waiting for %s", label)
				}
			}
			supervisorStopTimeout = tc.timeout
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.yaml")
			must(os.WriteFile(cfgPath, []byte("home_dir: "+home+"\nserver:\n  ops_addr: 127.0.0.1:0\n"), 0o600))
			sec, err := botruntime.OpenSecretStore(home)
			must(err)
			must(sec.Set("slow", "openai_key", "sk-slow-test"))
			_ = sec.Close()

			// Seed 阶段禁用通道阻塞，避免 rt.Close 触发 MCP DELETE 时卡住。
			mu.Lock()
			ready, closing, rel = nil, nil, nil
			mu.Unlock()
			seedRT, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
			must(err)
			def := "id: slow\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\nendpoints:\n  - id: hold\n    kind: http\n    url: " + mcpSrv.URL + "\n"
			must(seedRT.PushBot("slow", []byte(def)))
			must(seedRT.StartBot("slow"))
			_ = seedRT.Close()

			rowReady, rowClosing, rowRel := make(chan struct{}), make(chan struct{}), make(chan struct{})
			mu.Lock()
			ready, closing, rel = rowReady, rowClosing, rowRel
			mu.Unlock()
			release := func() { closeCh(&rel) }

			logBuf := &syncLogBuffer{}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- Run(ctx, home, cfgPath, logBuf) }()
			stopped := false
			t.Cleanup(func() {
				release()
				cancel()
				if !stopped {
					if err := <-done; err != nil {
						t.Errorf("Run cleanup error: %v", err)
					}
				}
			})

			waitCh(rowReady, "MCP session ready")
			cancel()
			waitCh(rowClosing, "MCP DELETE")
			time.Sleep(tc.holdWait)

			botLock, ctrlLock := filepath.Join(home, "bots", "slow", ".lock"), SocketPath(home)+".lock"
			assertLockState(t, botLock, false)
			assertLockState(t, ctrlLock, false)
			_, err = os.Stat(SocketPath(home))
			must(err)
			if err := Run(context.Background(), home, cfgPath, io.Discard); !errors.Is(err, localipc.ErrAlreadyRunning) {
				t.Fatalf("expected ErrAlreadyRunning while bot holds lock, got %v", err)
			}
			select {
			case err := <-done:
				t.Fatalf("Run exited early: %v", err)
			default:
			}
			warns := strings.Count(logBuf.String(), "waiting for bots to exit after stop timeout")
			if tc.wantWarn && (warns != 1 || !strings.Contains(logBuf.String(), "slow")) {
				t.Fatalf("expected 1 timeout warning naming slow, got %d; logs=%s", warns, logBuf.String())
			}
			if !tc.wantWarn && warns != 0 {
				t.Fatalf("unexpected timeout warning: %s", logBuf.String())
			}

			release()
			stopped = true
			must(<-done)
			assertLockState(t, botLock, true)
			assertLockState(t, ctrlLock, true)
			if _, err := os.Stat(SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected control.sock removed after exit, got %v", err)
			}
		})
	}
}

func assertLockState(t *testing.T, lockPath string, wantFree bool) {
	t.Helper()
	lk := flock.New(lockPath)
	ok, err := lk.TryLock()
	if err != nil {
		t.Fatalf("TryLock(%s): %v", lockPath, err)
	}
	if ok {
		_ = lk.Unlock()
	}
	if ok != wantFree {
		t.Fatalf("lock %s free=%v want=%v", lockPath, ok, wantFree)
	}
}
