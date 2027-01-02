package app

// 说明：本测试需要临时调短包内私有变量 supervisorStopTimeout，
// 以验证超过停机超时阈值后控制锁仍持续持有且仅输出一条警告日志；
// 为避免新增对外配置项或导出测试钩子，因此保留为内部测试文件。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/localipc"
	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/secret"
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

func TestShutdownExceedingSupervisorTimeoutHoldsControlLockUntilBotExits(t *testing.T) {
	origTimeout := supervisorStopTimeout
	supervisorStopTimeout = 150 * time.Millisecond
	t.Cleanup(func() {
		supervisorStopTimeout = origTimeout
	})

	triggers := []struct {
		name string
		stop func(t *testing.T, home string, cancel context.CancelFunc)
	}{
		{
			name: "context_cancel",
			stop: func(_ *testing.T, _ string, cancel context.CancelFunc) {
				cancel()
			},
		},
		{
			name: "post_stop",
			stop: func(t *testing.T, home string, _ context.CancelFunc) {
				t.Helper()
				cli := localipc.NewClient(SocketPath(home), 2*time.Second)
				if err := cli.Stop(context.Background()); err != nil {
					t.Fatalf("cli.Stop: %v", err)
				}
			},
		},
	}

	for _, tc := range triggers {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			opsAddr := ln.Addr().String()
			if err := ln.Close(); err != nil {
				t.Fatalf("close listener: %v", err)
			}
			rawCfg := "home_dir: " + home + "\nserver:\n  ops_addr: " + opsAddr + "\n"
			if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(rawCfg), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			botClosing := make(chan struct{})
			releaseBotClose := make(chan struct{})
			var closingOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseBotClose) }) }
			t.Cleanup(release)

			mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodDelete:
					closingOnce.Do(func() { close(botClosing) })
					select {
					case <-releaseBotClose:
					case <-r.Context().Done():
					}
					w.WriteHeader(http.StatusOK)
				case http.MethodGet:
					w.WriteHeader(http.StatusMethodNotAllowed)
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
						w.Header().Set("Mcp-Session-Id", "timeout-session-1")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"result": map[string]any{
								"protocolVersion": "2025-03-26",
								"capabilities":    map[string]any{"tools": map[string]any{}},
								"serverInfo":      map[string]any{"name": "hold", "version": "0.1.0"},
							},
						})
					case "notifications/initialized":
						w.WriteHeader(http.StatusAccepted)
					case "tools/list":
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"result":  map[string]any{"tools": []any{}},
						})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"error":   map[string]any{"code": -32601, "message": "method not found"},
						})
					}
				default:
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(mcpSrv.Close)

			logBuf := &syncLogBuffer{}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- Run(ctx, home, filepath.Join(home, "config.yaml"), logBuf)
			}()
			stopped := false
			t.Cleanup(func() {
				release()
				cancel()
				if stopped {
					return
				}
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("Run cleanup error: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Errorf("timed out waiting for Run to exit")
				}
			})

			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				resp, err := http.Get("http://" + opsAddr + "/healthz")
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			var pairRes opsapi.PairIssueResponse
			for time.Now().Before(deadline) {
				pairRes, err = Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "timeout-test"})
				if err == nil && pairRes.Code != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err != nil || pairRes.Code == "" {
				t.Fatalf("Pair: res=%+v err=%v", pairRes, err)
			}
			exchangeBody, _ := json.Marshal(opsapi.PairRedeemRequest{Code: pairRes.Code})
			exResp, err := http.Post("http://"+opsAddr+"/v1/ops/pair/exchange", "application/json", bytes.NewReader(exchangeBody))
			if err != nil {
				t.Fatalf("pair exchange: %v", err)
			}
			var redeemed opsapi.PairRedeemResponse
			_ = json.NewDecoder(exResp.Body).Decode(&redeemed)
			_ = exResp.Body.Close()
			if exResp.StatusCode != http.StatusOK || redeemed.Token == "" {
				t.Fatalf("pair exchange status=%d resp=%+v", exResp.StatusCode, redeemed)
			}
			token := redeemed.Token

			doReq := func(method, url, contentType string, body []byte) []byte {
				t.Helper()
				var rd io.Reader
				if body != nil {
					rd = bytes.NewReader(body)
				}
				req, err := http.NewRequest(method, url, rd)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+token)
				if contentType != "" {
					req.Header.Set("Content-Type", contentType)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, url, err)
				}
				defer func() { _ = resp.Body.Close() }()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("read response: %v", err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s %s status=%d body=%s", method, url, resp.StatusCode, string(raw))
				}
				return raw
			}

			pubRaw := doReq(http.MethodGet, "http://"+opsAddr+"/v1/ops/secrets/public-key", "", nil)
			var pubResp opsapi.SealPublicKeyResponse
			if err := json.Unmarshal(pubRaw, &pubResp); err != nil {
				t.Fatalf("decode pubkey: %v", err)
			}
			pubKey, err := base64.StdEncoding.DecodeString(pubResp.PublicKey)
			if err != nil {
				t.Fatalf("decode pubkey base64: %v", err)
			}
			sealed, err := secret.Seal(pubKey, "sk-timeout-test")
			if err != nil {
				t.Fatalf("secret.Seal: %v", err)
			}
			secPayload, _ := json.Marshal(opsapi.SetSecretRequest{
				Algorithm:  secret.SealAlgorithm,
				Ciphertext: base64.StdEncoding.EncodeToString(sealed),
			})
			doReq(http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/slow/secrets/openai_key", "application/json", secPayload)
			slowDef := "id: slow\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\nendpoints:\n  - id: hold\n    kind: http\n    url: " + mcpSrv.URL + "\n"
			doReq(http.MethodPut, "http://"+opsAddr+"/v1/ops/bots/slow", "application/yaml", []byte(slowDef))
			doReq(http.MethodPost, "http://"+opsAddr+"/v1/ops/bots/slow/start", "application/json", nil)

			tc.stop(t, home, cancel)

			select {
			case <-botClosing:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for slow bot MCP session DELETE during shutdown")
			}

			// 等待超过 supervisorStopTimeout（150ms），确认停机不提前释放控制锁且只打一条警告日志。
			time.Sleep(300 * time.Millisecond)

			botLockPath := filepath.Join(home, "bots", "slow", ".lock")
			ctrlLockPath := SocketPath(home) + ".lock"
			for name, p := range map[string]string{"bot slow": botLockPath, "control.sock": ctrlLockPath} {
				lk := flock.New(p)
				ok, err := lk.TryLock()
				if err != nil {
					t.Fatalf("TryLock(%s): %v", name, err)
				}
				if ok {
					_ = lk.Unlock()
					t.Fatalf("expected %s lock held past supervisorStopTimeout", name)
				}
			}
			if _, err := os.Stat(SocketPath(home)); err != nil {
				t.Fatalf("expected control.sock still present past timeout, got %v", err)
			}
			if err := Run(context.Background(), home, filepath.Join(home, "config.yaml"), io.Discard); !errors.Is(err, localipc.ErrAlreadyRunning) {
				t.Fatalf("expected second Run ErrAlreadyRunning past timeout, got %v", err)
			}
			select {
			case err := <-done:
				t.Fatalf("expected Run still waiting past timeout, exited early with %v", err)
			default:
			}
			logs := logBuf.String()
			if got := strings.Count(logs, "waiting for bots to exit after stop timeout"); got != 1 {
				t.Fatalf("expected exactly 1 stop timeout warning log, got %d; logs=%s", got, logs)
			}
			if !strings.Contains(logs, "slow") {
				t.Fatalf("expected stop timeout warning log to name slow; logs=%s", logs)
			}

			release()
			stopped = true
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("expected clean exit nil error, got %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for Run to exit after releasing slow bot")
			}

			for name, p := range map[string]string{"bot slow": botLockPath, "control.sock": ctrlLockPath} {
				lk := flock.New(p)
				ok, err := lk.TryLock()
				if err != nil || !ok {
					t.Fatalf("expected %s lock released after exit: ok=%v err=%v", name, ok, err)
				}
				_ = lk.Unlock()
			}
			if _, err := os.Stat(SocketPath(home)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected control.sock removed after exit, got %v", err)
			}
			if _, err := Pair(context.Background(), home, opsapi.PairIssueRequest{Label: "after-exit"}); !errors.Is(err, localipc.ErrNotRunning) {
				t.Fatalf("expected ErrNotRunning after exit, got %v", err)
			}
		})
	}
}
