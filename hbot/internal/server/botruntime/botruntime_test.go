package botruntime_test

import (
	"bytes"
	"context"
	"database/sql"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/gofrs/flock"
	"github.com/thejerf/suture/v4"
	_ "modernc.org/sqlite"
)

func TestRestartBotLeavesSiblingRunning(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	before := botsByID(rt.ListBots())
	if before["alpha"].State != "running" || before["beta"].State != "running" {
		t.Fatalf("expected both bots running, got %+v", rt.ListBots())
	}
	startedBeta := before["beta"].StartedAt

	if err := rt.RestartBot("alpha"); err != nil {
		t.Fatalf("RestartBot alpha: %v", err)
	}
	after := botsByID(rt.ListBots())
	if after["alpha"].State != "running" {
		t.Fatalf("expected alpha running after restart, got %+v", after["alpha"])
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
	if !after["beta"].StartedAt.Equal(startedBeta) {
		t.Fatalf("beta StartedAt changed across alpha restart: before=%s after=%s", startedBeta, after["beta"].StartedAt)
	}
}

func TestBotDefinitionsReloadOnRuntimeRestart(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-test-alpha")
	setTestSecret(t, home, "beta", "openai_key", "sk-test-beta")
	setTestSecret(t, home, "gamma", "openai_key", "sk-test-gamma")

	rt1, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New 1: %v", err)
	}
	for id, prompt := range map[string]string{
		"alpha": "stay-stopped",
		"beta":  "resume-running",
		"gamma": "stopped-explicitly",
	} {
		raw := []byte("id: " + id + "\nsystem_prompt: " + prompt + "\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt1.PushBot(id, raw); err != nil {
			_ = rt1.Close()
			t.Fatalf("PushBot %s: %v", id, err)
		}
	}
	// beta 显式启动，重启后应恢复运行；alpha 未启动、gamma 启动后又停止，重启后均应保持停止。
	if err := rt1.StartBot("beta"); err != nil {
		_ = rt1.Close()
		t.Fatalf("StartBot beta: %v", err)
	}
	if err := rt1.StartBot("gamma"); err != nil {
		_ = rt1.Close()
		t.Fatalf("StartBot gamma: %v", err)
	}
	if err := rt1.StopBot("gamma"); err != nil {
		_ = rt1.Close()
		t.Fatalf("StopBot gamma: %v", err)
	}
	if err := rt1.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}

	rt2, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New 2: %v", err)
	}
	defer func() { _ = rt2.Close() }()
	got, err := rt2.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot after restart: %v", err)
	}
	if got.SystemPrompt != "stay-stopped" || got.LLM.APIKey != "${secret.openai_key}" {
		t.Fatalf("unexpected reloaded bot definition: %+v", got)
	}
	if err := rt2.Start(context.Background()); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	byID := botsByID(rt2.ListBots())
	if byID["alpha"].State != "stopped" {
		t.Fatalf("expected unstarted alpha to remain stopped after restart, got %+v", byID["alpha"])
	}
	if byID["beta"].State != "running" {
		t.Fatalf("expected started beta to resume running after restart, got %+v", byID["beta"])
	}
	if byID["gamma"].State != "stopped" {
		t.Fatalf("expected explicitly stopped gamma to remain stopped after restart, got %+v", byID["gamma"])
	}
}

func TestGetBotReadsDirectlyFromDB(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	home := rt.Config().HomeDir
	updatedYAML := "id: alpha\nsystem_prompt: edited-in-db\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
	updateBotDefYAMLInDB(t, home, "alpha", updatedYAML)

	got, err := rt.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot alpha: %v", err)
	}
	if got.SystemPrompt != "edited-in-db" {
		t.Fatalf("expected GetBot to read directly from state.db, got system_prompt=%q", got.SystemPrompt)
	}
}

func startTwoHealthyBots(t *testing.T) *botruntime.Runtime {
	t.Helper()
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-test-alpha")
	setTestSecret(t, home, "beta", "openai_key", "sk-test-beta")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		_ = rt.Close()
		t.Fatalf("Start: %v", err)
	}
	for _, id := range []string{"alpha", "beta"} {
		raw := []byte("id: " + id + "\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot(id, raw); err != nil {
			_ = rt.Close()
			t.Fatalf("PushBot %s: %v", id, err)
		}
		if err := rt.StartBot(id); err != nil {
			_ = rt.Close()
			t.Fatalf("StartBot %s: %v", id, err)
		}
	}
	return rt
}

func TestStartIsolatesBrokenBotDefinitionInDB(t *testing.T) {
	cases := []struct {
		name  string
		badID string
		setup func(t *testing.T, home, cfgPath string)
	}{
		{
			name:  "broken yaml in state.db",
			badID: "broken",
			setup: func(t *testing.T, home, _ string) {
				t.Helper()
				writeRawBotDefDB(t, home, "broken", ":\nbad")
			},
		},
		{
			name:  "telegram auth failure",
			badID: "telegram-bad",
			setup: func(t *testing.T, home, cfgPath string) {
				t.Helper()
				tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/getMe") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
				}))
				t.Cleanup(tg.Close)
				setTestSecret(t, home, "telegram-bad", "openai_key", "sk-test-tg")
				setTestSecret(t, home, "telegram-bad", "tg_token", "000000:invalid-token")
				pushBotOffline(t, home, cfgPath, "telegram-bad", `id: telegram-bad
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
telegram:
  enabled: true
  api_base_url: `+tg.URL+`
  token: ${secret.tg_token}
`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.yaml")
			writeTestConfig(t, cfgPath, home)
			setTestSecret(t, home, "healthy", "openai_key", "sk-test-healthy")
			pushBotOffline(t, home, cfgPath, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
  api_key: ${secret.openai_key}
`)
			tc.setup(t, home, cfgPath)

			rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
			if err != nil {
				t.Fatalf("New should succeed despite isolated bot failure: %v", err)
			}
			defer func() { _ = rt.Close() }()
			if err := rt.Start(context.Background()); err != nil {
				t.Fatalf("Start should isolate %s failure: %v", tc.badID, err)
			}
			byID := botsByID(rt.ListBots())
			if byID["healthy"].State != "running" {
				t.Fatalf("expected healthy running, got %+v", rt.ListBots())
			}
			bad := byID[tc.badID]
			if bad.State != "failed" || strings.TrimSpace(bad.LastError) == "" {
				t.Fatalf("expected %s failed with reason, got %+v", tc.badID, bad)
			}
		})
	}
}

func pushBotOffline(t *testing.T, home, cfgPath, id, body string) {
	t.Helper()
	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New offline: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.PushBot(id, []byte(body)); err != nil {
		t.Fatalf("PushBot %s: %v", id, err)
	}
	// 测试中写入的预置 Bot 需要标记为期望运行，以验证服务端重启时的恢复与故障隔离行为。
	setBotDesiredStateInDB(t, home, id, "running")
}

func setBotDesiredStateInDB(t *testing.T, home, id, state string) {
	t.Helper()
	path := filepath.Join(home, "bots", id, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE bot_definitions SET desired_state = ? WHERE id = ?`, state, id); err != nil {
		t.Fatal(err)
	}
}

func updateBotDefYAMLInDB(t *testing.T, home, id, rawYAML string) {
	t.Helper()
	path := filepath.Join(home, "bots", id, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE bot_definitions SET definition_yaml = ? WHERE id = ?`, rawYAML, id); err != nil {
		t.Fatal(err)
	}
}

func writeRawBotDefDB(t *testing.T, home, id, rawYAML string) {
	t.Helper()
	dir := filepath.Join(home, "bots", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS bot_definitions (
		id TEXT PRIMARY KEY,
		definition_yaml TEXT NOT NULL,
		desired_state TEXT NOT NULL DEFAULT 'stopped',
		updated_at TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO bot_definitions(id, definition_yaml, desired_state, updated_at) VALUES(?, ?, 'running', '2026-01-01T00:00:00Z')`, id, rawYAML); err != nil {
		t.Fatal(err)
	}
}

func readBotDefYAMLFromDB(t *testing.T, home, id string) (string, bool) {
	t.Helper()
	path := filepath.Join(home, "bots", id, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw string
	err = db.QueryRow(`SELECT definition_yaml FROM bot_definitions WHERE id = ?`, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return raw, true
}

func setTestSecret(t *testing.T, home, botID, scope, value string) {
	t.Helper()
	store, err := botruntime.OpenSecretStore(home)
	if err != nil {
		t.Fatalf("OpenSecretStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Set(botID, scope, value); err != nil {
		t.Fatalf("store.Set(%s, %s): %v", botID, scope, err)
	}
}

func writeTestConfig(t *testing.T, cfgPath, home string) {
	t.Helper()
	raw := "home_dir: " + home + "\n"
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func botsByID(list []opsapi.BotInfo) map[string]opsapi.BotInfo {
	out := make(map[string]opsapi.BotInfo, len(list))
	for _, b := range list {
		out[b.ID] = b
	}
	return out
}

func waitForBotState(t *testing.T, rt *botruntime.Runtime, id, wantState string) opsapi.BotInfo {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		info := botsByID(rt.ListBots())[id]
		if info.State == wantState {
			return info
		}
		time.Sleep(15 * time.Millisecond)
	}
	got := botsByID(rt.ListBots())[id]
	t.Fatalf("bot %s did not reach state %q in time, last=%+v", id, wantState, got)
	return got
}

func TestSingleBotErrorRestartsViaSutureWithoutAffectingSibling(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-test-alpha")
	setTestSecret(t, home, "beta", "openai_key", "sk-test-beta")

	var (
		mu        sync.Mutex
		termEvent int
	)
	sup := suture.New("test-restart", suture.Spec{
		FailureThreshold: 1,
		FailureBackoff:   50 * time.Millisecond,
		FailureDecay:     1,
		EventHook: func(ev suture.Event) {
			if ev.Type() == suture.EventTypeServiceTerminate {
				mu.Lock()
				termEvent++
				mu.Unlock()
			}
		},
	})
	supCtx, supCancel := context.WithCancel(context.Background())
	supDone := sup.ServeBackground(supCtx)
	t.Cleanup(func() {
		supCancel()
		if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("supDone error: %v", err)
		}
	})

	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    home,
		ConfigPath: cfgPath,
		LogWriter:  io.Discard,
		Supervisor: sup,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()

	var alphaAttempts atomic.Int32
	alphaRecovered := make(chan struct{})
	botruntime.SetBotRunnerForTest(rt, func(ctx context.Context, bc config.BotConfig, onReady func()) error {
		onReady()
		if bc.ID == "alpha" && alphaAttempts.Add(1) == 1 {
			return errors.New("simulated runtime crash")
		}
		if bc.ID == "alpha" {
			close(alphaRecovered)
		}
		<-ctx.Done()
		return ctx.Err()
	})

	for _, id := range []string{"alpha", "beta"} {
		raw := []byte("id: " + id + "\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot(id, raw); err != nil {
			t.Fatalf("PushBot %s: %v", id, err)
		}
	}
	if err := rt.StartBot("beta"); err != nil {
		t.Fatalf("StartBot beta: %v", err)
	}
	betaStarted := botsByID(rt.ListBots())["beta"].StartedAt

	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot alpha: %v", err)
	}
	select {
	case <-alphaRecovered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for alpha restart after runtime error")
	}

	alphaInfo := waitForBotState(t, rt, "alpha", "running")
	if alphaInfo.LastError != "" {
		t.Fatalf("expected alpha LastError cleared after restart, got %+v", alphaInfo)
	}
	betaAfter := botsByID(rt.ListBots())["beta"]
	if betaAfter.State != "running" || !betaAfter.StartedAt.Equal(betaStarted) {
		t.Fatalf("expected beta unaffected across alpha restart: before=%s after=%+v", betaStarted, betaAfter)
	}
	mu.Lock()
	gotTerm := termEvent
	mu.Unlock()
	if gotTerm == 0 {
		t.Fatal("expected suture EventTypeServiceTerminate for alpha crash")
	}
}

func TestSingleBotPanicRestartsViaSutureWithoutAffectingSibling(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-test-alpha")
	setTestSecret(t, home, "beta", "openai_key", "sk-test-beta")

	var panicEvents atomic.Int32
	sup := suture.New("test-panic", suture.Spec{
		FailureThreshold: 1,
		FailureBackoff:   50 * time.Millisecond,
		FailureDecay:     1,
		EventHook: func(ev suture.Event) {
			if ev.Type() == suture.EventTypeServicePanic {
				panicEvents.Add(1)
			}
		},
	})
	supCtx, supCancel := context.WithCancel(context.Background())
	supDone := sup.ServeBackground(supCtx)
	t.Cleanup(func() {
		supCancel()
		if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("supDone error: %v", err)
		}
	})

	rt, err := botruntime.New(botruntime.Options{
		HomeDir:    home,
		ConfigPath: cfgPath,
		LogWriter:  io.Discard,
		Supervisor: sup,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()

	var alphaAttempts atomic.Int32
	alphaRecovered := make(chan struct{})
	botruntime.SetBotRunnerForTest(rt, func(ctx context.Context, bc config.BotConfig, onReady func()) error {
		onReady()
		if bc.ID == "alpha" && alphaAttempts.Add(1) == 1 {
			panic("simulated bot panic")
		}
		if bc.ID == "alpha" {
			close(alphaRecovered)
		}
		<-ctx.Done()
		return ctx.Err()
	})

	for _, id := range []string{"alpha", "beta"} {
		raw := []byte("id: " + id + "\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot(id, raw); err != nil {
			t.Fatalf("PushBot %s: %v", id, err)
		}
	}
	if err := rt.StartBot("beta"); err != nil {
		t.Fatalf("StartBot beta: %v", err)
	}
	betaStarted := botsByID(rt.ListBots())["beta"].StartedAt

	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot alpha: %v", err)
	}
	select {
	case <-alphaRecovered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for alpha restart after panic")
	}

	waitForBotState(t, rt, "alpha", "running")
	betaAfter := botsByID(rt.ListBots())["beta"]
	if betaAfter.State != "running" || !betaAfter.StartedAt.Equal(betaStarted) {
		t.Fatalf("expected beta unaffected across alpha panic: before=%s after=%+v", betaStarted, betaAfter)
	}
	if panicEvents.Load() == 0 {
		t.Fatal("expected suture EventTypeServicePanic for alpha panic")
	}
}

func TestInitialStartupFailureDoesNotRetryInfinitely(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "fail-once", "openai_key", "sk-test-fail")
	setTestSecret(t, home, "locked", "openai_key", "sk-test-locked")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()

	// 预先占用 locked 的 .lock 文件锁。
	lockedDir := filepath.Join(home, "bots", "locked")
	if err := os.MkdirAll(lockedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lk := flock.New(filepath.Join(lockedDir, ".lock"))
	ok, err := lk.TryLock()
	if err != nil || !ok {
		t.Fatalf("pre-lock failed: ok=%v err=%v", ok, err)
	}
	defer func() { _ = lk.Unlock() }()

	var attempts atomic.Int32
	botruntime.SetBotRunnerForTest(rt, func(_ context.Context, _ config.BotConfig, _ func()) error {
		attempts.Add(1)
		return errors.New("permanent startup failure")
	})

	for _, id := range []string{"fail-once", "locked"} {
		raw := []byte("id: " + id + "\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot(id, raw); err != nil {
			t.Fatalf("PushBot %s: %v", id, err)
		}
	}
	if err := rt.StartBot("fail-once"); err == nil {
		t.Fatal("expected StartBot fail-once to return error")
	}
	if err := rt.StartBot("locked"); err == nil || !strings.Contains(err.Error(), "lock held") {
		t.Fatalf("expected StartBot locked to fail with lock held, got %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := attempts.Load(); got != 1 {
		t.Fatalf("expected permanent initial startup failure attempted once (no retry loop), got %d", got)
	}
	byID := botsByID(rt.ListBots())
	if byID["fail-once"].State != "failed" || !strings.Contains(byID["fail-once"].LastError, "permanent startup failure") {
		t.Fatalf("unexpected fail-once status: %+v", byID["fail-once"])
	}
	if byID["locked"].State != "failed" || !strings.Contains(byID["locked"].LastError, "lock held") {
		t.Fatalf("unexpected locked status: %+v", byID["locked"])
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type panicLogWriter struct {
	match1    string
	match2    string
	panicMsg  string
	triggered atomic.Bool
	count     atomic.Int32
}

func (w *panicLogWriter) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, w.match1) && strings.Contains(s, w.match2) {
		if w.triggered.CompareAndSwap(false, true) {
			w.count.Add(1)
			panic(w.panicMsg)
		}
	}
	return len(p), nil
}

type eventMockMCPServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	events []contract.EventEnvelope
}

func newEventMockMCPServer(t *testing.T, name string) *eventMockMCPServer {
	t.Helper()
	m := &eventMockMCPServer{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodPost:
			var req struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Method  string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch req.Method {
			case "initialize":
				w.Header().Set("Mcp-Session-Id", "sess-"+name)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"protocolVersion": "2025-03-26",
						"capabilities":    map[string]any{"tools": map[string]any{}},
						"serverInfo":      map[string]any{"name": name, "version": "0.1.0"},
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
			case contract.MethodEventsList:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": contract.EventListResult{
						Events: []contract.EventDef{
							{Name: "ping", DeliveryModes: []contract.EventDeliveryMode{contract.EventDeliveryPoll}},
						},
					},
				})
			case contract.MethodEventsPoll:
				m.mu.Lock()
				out := m.events
				m.events = nil
				m.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  contract.EventPollResult{Events: out},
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
	t.Cleanup(m.srv.Close)
	return m
}

func (m *eventMockMCPServer) push(id, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(map[string]string{"text": text})
	m.events = append(m.events, contract.EventEnvelope{
		EventID:   id,
		EventName: "ping",
		Cursor:    id,
		Timestamp: time.Now().UTC(),
		Data:      raw,
	})
}

func TestRealBotCoreServePanicRecoversAndRestartsWithoutAffectingSibling(t *testing.T) {
	t.Run("after_ready", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.yaml")
		writeTestConfig(t, cfgPath, home)
		setTestSecret(t, home, "alpha", "openai_key", "sk-real-alpha")
		setTestSecret(t, home, "beta", "openai_key", "sk-real-beta")

		mcpSrv := newEventMockMCPServer(t, "panic-alpha")
		var llmReqs atomic.Int32
		secondReqCh := make(chan struct{})
		stopLLM := make(chan struct{})
		var secondOnce sync.Once
		llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if llmReqs.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"forced failure","type":"invalid_request_error"}}`))
				return
			}
			secondOnce.Do(func() { close(secondReqCh) })
			select {
			case <-stopLLM:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(llmSrv.Close)
		// 注册在 llmSrv.Close 之后（LIFO 先执行），避免未读 r.Body 时 HTTP/1.1 不触发 r.Context().Done() 导致 Close 阻塞。
		t.Cleanup(func() { close(stopLLM) })

		logW := &panicLogWriter{
			match1:   "botcore: step failed",
			match2:   "bot_id=alpha",
			panicMsg: "boom inside botcore serve",
		}
		var (
			evMu      sync.Mutex
			termErrs  []string
			panicEv   int
			termReady = make(chan struct{})
			termOnce  sync.Once
		)
		sup := suture.New("real-panic-after-ready", suture.Spec{
			FailureThreshold: 1,
			FailureBackoff:   50 * time.Millisecond,
			FailureDecay:     1,
			EventHook: func(ev suture.Event) {
				switch e := ev.(type) {
				case suture.EventServicePanic:
					evMu.Lock()
					panicEv++
					evMu.Unlock()
				case suture.EventServiceTerminate:
					evMu.Lock()
					if e.Err != nil {
						termErrs = append(termErrs, fmt.Sprint(e.Err))
					}
					evMu.Unlock()
					termOnce.Do(func() { close(termReady) })
				}
			},
		})
		supCtx, supCancel := context.WithCancel(context.Background())
		supDone := sup.ServeBackground(supCtx)
		t.Cleanup(func() {
			supCancel()
			if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("supDone error: %v", err)
			}
		})

		rt, err := botruntime.New(botruntime.Options{
			HomeDir:    home,
			ConfigPath: cfgPath,
			LogWriter:  logW,
			Supervisor: sup,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = rt.Close() }()

		alphaDef := "id: alpha\npoll_interval: 20ms\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  base_url: " + llmSrv.URL + "\n  api_key: ${secret.openai_key}\nendpoints:\n  - id: panic-alpha\n    kind: http\n    url: " + mcpSrv.srv.URL + "\n"
		betaDef := "id: beta\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
		if err := rt.PushBot("alpha", []byte(alphaDef)); err != nil {
			t.Fatalf("PushBot alpha: %v", err)
		}
		if err := rt.PushBot("beta", []byte(betaDef)); err != nil {
			t.Fatalf("PushBot beta: %v", err)
		}
		if err := rt.StartBot("beta"); err != nil {
			t.Fatalf("StartBot beta: %v", err)
		}
		betaStarted := botsByID(rt.ListBots())["beta"].StartedAt
		if err := rt.StartBot("alpha"); err != nil {
			t.Fatalf("StartBot alpha: %v", err)
		}

		// 投递一条真实 MCP 事件，触发 botcore 主循环调用 LLM 并在 inst.Serve 子协程中写失败日志触发 panic。
		mcpSrv.push("ev-1", "trigger panic")

		select {
		case <-termReady:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for suture EventServiceTerminate after botcore panic")
		}
		select {
		case <-secondReqCh:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for alpha to restart and process retained todo")
		}

		alphaInfo := waitForBotState(t, rt, "alpha", "running")
		if alphaInfo.LastError != "" {
			t.Fatalf("expected alpha LastError cleared after restart, got %+v", alphaInfo)
		}
		betaAfter := botsByID(rt.ListBots())["beta"]
		if betaAfter.State != "running" || !betaAfter.StartedAt.Equal(betaStarted) {
			t.Fatalf("expected beta unaffected across alpha panic: before=%s after=%+v", betaStarted, betaAfter)
		}
		evMu.Lock()
		gotPanicEv := panicEv
		gotTermErrs := append([]string(nil), termErrs...)
		evMu.Unlock()
		if gotPanicEv != 0 {
			t.Fatalf("expected panic recovered as ordinary error (no EventServicePanic), got %d", gotPanicEv)
		}
		joined := strings.Join(gotTermErrs, "\n")
		if !strings.Contains(joined, "boom inside botcore serve") || !strings.Contains(joined, "goroutine ") {
			t.Fatalf("expected terminate error to include panic value and stacktrace, got %q", joined)
		}
	})

	t.Run("before_ready", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.yaml")
		writeTestConfig(t, cfgPath, home)
		setTestSecret(t, home, "alpha", "openai_key", "sk-real-alpha-pre")
		setTestSecret(t, home, "beta", "openai_key", "sk-real-beta-pre")

		mcpSrv := newEventMockMCPServer(t, "panic-pre")
		logW := &panicLogWriter{
			match1:   "mcp: endpoint connected",
			match2:   "endpoint=panic-pre",
			panicMsg: "boom before ready",
		}
		sup := suture.New("real-panic-before-ready", suture.Spec{
			FailureThreshold: 1,
			FailureBackoff:   50 * time.Millisecond,
			FailureDecay:     1,
		})
		supCtx, supCancel := context.WithCancel(context.Background())
		supDone := sup.ServeBackground(supCtx)
		t.Cleanup(func() {
			supCancel()
			if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("supDone error: %v", err)
			}
		})

		rt, err := botruntime.New(botruntime.Options{
			HomeDir:    home,
			ConfigPath: cfgPath,
			LogWriter:  logW,
			Supervisor: sup,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = rt.Close() }()

		alphaDef := "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\nendpoints:\n  - id: panic-pre\n    kind: http\n    url: " + mcpSrv.srv.URL + "\n"
		betaDef := "id: beta\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n"
		if err := rt.PushBot("alpha", []byte(alphaDef)); err != nil {
			t.Fatalf("PushBot alpha: %v", err)
		}
		if err := rt.PushBot("beta", []byte(betaDef)); err != nil {
			t.Fatalf("PushBot beta: %v", err)
		}
		if err := rt.StartBot("beta"); err != nil {
			t.Fatalf("StartBot beta: %v", err)
		}
		betaStarted := botsByID(rt.ListBots())["beta"].StartedAt

		startErr := rt.StartBot("alpha")
		if startErr == nil || !strings.Contains(startErr.Error(), "boom before ready") || !strings.Contains(startErr.Error(), "goroutine ") {
			t.Fatalf("expected StartBot alpha error with panic value and stacktrace, got %v", startErr)
		}
		time.Sleep(150 * time.Millisecond)
		if got := logW.count.Load(); got != 1 {
			t.Fatalf("expected panic before ready not retried infinitely, got count=%d", got)
		}
		alphaInfo := botsByID(rt.ListBots())["alpha"]
		if alphaInfo.State != "failed" || !strings.Contains(alphaInfo.LastError, "boom before ready") {
			t.Fatalf("unexpected alpha status after pre-ready panic: %+v", alphaInfo)
		}
		lk := flock.New(filepath.Join(home, "bots", "alpha", ".lock"))
		ok, err := lk.TryLock()
		if err != nil || !ok {
			t.Fatalf("expected alpha lock released after pre-ready panic: ok=%v err=%v", ok, err)
		}
		_ = lk.Unlock()
		betaAfter := botsByID(rt.ListBots())["beta"]
		if betaAfter.State != "running" || !betaAfter.StartedAt.Equal(betaStarted) {
			t.Fatalf("expected beta unaffected after alpha pre-ready panic: before=%s after=%+v", betaStarted, betaAfter)
		}
	})
}

func TestWaitBotsStoppedEdgeCases(t *testing.T) {
	t.Run("backoff_bot_does_not_block", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.yaml")
		writeTestConfig(t, cfgPath, home)
		setTestSecret(t, home, "alpha", "openai_key", "sk-wait-backoff")

		logBuf := &safeBuffer{}
		sup := suture.New("wait-backoff", suture.Spec{
			FailureThreshold: 0.5,
			FailureBackoff:   5 * time.Second,
			BackoffJitter:    suture.NoJitter{},
			FailureDecay:     1,
		})
		supCtx, supCancel := context.WithCancel(context.Background())
		supDone := sup.ServeBackground(supCtx)

		rt, err := botruntime.New(botruntime.Options{
			HomeDir:    home,
			ConfigPath: cfgPath,
			LogWriter:  logBuf,
			Supervisor: sup,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = rt.Close() }()

		failCh := make(chan struct{})
		botruntime.SetBotRunnerForTest(rt, func(ctx context.Context, _ config.BotConfig, onReady func()) error {
			onReady()
			select {
			case <-failCh:
				return errors.New("enter backoff")
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot("alpha", raw); err != nil {
			t.Fatalf("PushBot alpha: %v", err)
		}
		if err := rt.StartBot("alpha"); err != nil {
			t.Fatalf("StartBot alpha: %v", err)
		}
		close(failCh)
		waitForBotState(t, rt, "alpha", "failed")

		supCancel()
		if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("supDone error: %v", err)
		}

		done := make(chan struct{})
		go func() {
			rt.WaitBotsStopped(50 * time.Millisecond)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected WaitBotsStopped to return immediately for bot waiting in backoff")
		}
		if strings.Contains(logBuf.String(), "waiting for bots to exit after stop timeout") {
			t.Fatalf("unexpected stop timeout warning for backoff bot: %s", logBuf.String())
		}
	})

	t.Run("slow_bot_waits_until_lock_released", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.yaml")
		writeTestConfig(t, cfgPath, home)
		setTestSecret(t, home, "alpha", "openai_key", "sk-wait-slow")

		logBuf := &safeBuffer{}
		sup := suture.New("wait-slow", suture.Spec{
			Timeout: 60 * time.Millisecond,
		})
		supCtx, supCancel := context.WithCancel(context.Background())
		supDone := sup.ServeBackground(supCtx)

		rt, err := botruntime.New(botruntime.Options{
			HomeDir:    home,
			ConfigPath: cfgPath,
			LogWriter:  logBuf,
			Supervisor: sup,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer func() { _ = rt.Close() }()

		releaseCh := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-releaseCh:
			default:
				close(releaseCh)
			}
		})
		stoppingCh := make(chan struct{})
		botruntime.SetBotRunnerForTest(rt, func(ctx context.Context, _ config.BotConfig, onReady func()) error {
			onReady()
			<-ctx.Done()
			close(stoppingCh)
			<-releaseCh
			return ctx.Err()
		})
		raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
		if err := rt.PushBot("alpha", raw); err != nil {
			t.Fatalf("PushBot alpha: %v", err)
		}
		if err := rt.StartBot("alpha"); err != nil {
			t.Fatalf("StartBot alpha: %v", err)
		}

		supCancel()
		<-stoppingCh
		if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("supDone error: %v", err)
		}

		waitedCh := make(chan struct{})
		go func() {
			rt.WaitBotsStopped(80 * time.Millisecond)
			close(waitedCh)
		}()

		time.Sleep(180 * time.Millisecond)
		select {
		case <-waitedCh:
			t.Fatal("expected WaitBotsStopped to keep waiting after timeout")
		default:
		}
		lockPath := filepath.Join(home, "bots", "alpha", ".lock")
		lk := flock.New(lockPath)
		ok, err := lk.TryLock()
		if err != nil {
			t.Fatalf("TryLock: %v", err)
		}
		if ok {
			_ = lk.Unlock()
			t.Fatal("expected alpha lock still held while Serve has not exited")
		}
		if got := strings.Count(logBuf.String(), "waiting for bots to exit after stop timeout"); got != 1 {
			t.Fatalf("expected exactly 1 stop timeout warning, got %d; logs=%s", got, logBuf.String())
		}
		if !strings.Contains(logBuf.String(), "alpha") {
			t.Fatalf("expected stop timeout warning to name alpha; logs=%s", logBuf.String())
		}

		close(releaseCh)
		select {
		case <-waitedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for WaitBotsStopped after releasing slow bot")
		}
		ok, err = lk.TryLock()
		if err != nil || !ok {
			t.Fatalf("expected alpha lock released immediately when WaitBotsStopped returned: ok=%v err=%v", ok, err)
		}
		_ = lk.Unlock()
	})
}
