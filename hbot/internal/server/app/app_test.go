package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStartIsolatesFailedBot(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	writeTestBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
`)
	writeTestBot(t, home, "broken", `id: broken
llm:
  provider: openai
  model: gpt-4o-mini
`)
	if err := SecretSet(home, cfgPath, "healthy", "llm", "sk-test-healthy"); err != nil {
		t.Fatalf("SecretSet healthy: %v", err)
	}

	var logs bytes.Buffer
	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: &logs})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()

	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start should succeed despite one failed bot: %v", err)
	}

	byID := botsByID(a.ListBots())
	healthy, ok := byID["healthy"]
	if !ok || healthy.State != "running" {
		t.Fatalf("expected healthy bot running, got %+v", a.ListBots())
	}
	broken, ok := byID["broken"]
	if !ok || broken.State != "failed" || strings.TrimSpace(broken.LastError) == "" {
		t.Fatalf("expected broken bot failed with reason, got %+v", broken)
	}
	if !strings.Contains(logs.String(), "broken") {
		t.Fatalf("expected failure log to mention broken bot, logs=%q", logs.String())
	}
}

func TestStartAllowsEmptyBotList(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)

	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()

	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start with empty bots: %v", err)
	}
	if ids := a.ListIDs(); len(ids) != 0 {
		t.Fatalf("expected no running bots, got %v", ids)
	}
	if bots := a.ListBots(); len(bots) != 0 {
		t.Fatalf("expected empty bot list, got %+v", bots)
	}
}

func TestStartKeepsBotStartedBeforeServerLoop(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	writeTestBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
`)
	if err := SecretSet(home, cfgPath, "healthy", "llm", "sk-test-healthy"); err != nil {
		t.Fatalf("SecretSet: %v", err)
	}

	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()

	if err := a.StartBot("healthy"); err != nil {
		t.Fatalf("StartBot before App.Start: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := botsByID(a.ListBots())["healthy"]; got.State != "running" {
		t.Fatalf("expected healthy running after overlapping start, got %+v", got)
	}
	if err := a.StopBot("healthy"); err != nil {
		t.Fatalf("StopBot: %v", err)
	}
	got := botsByID(a.ListBots())["healthy"]
	if got.State == "failed" || strings.TrimSpace(got.LastError) != "" {
		t.Fatalf("stopped healthy bot must not keep a stale failed mark, got %+v", got)
	}
}

func TestExportDoesNotBlockOtherBotOps(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	writeTestBot(t, home, "alpha", `id: alpha
llm:
  provider: openai
  model: gpt-4o-mini
`)
	writeTestBot(t, home, "beta", `id: beta
llm:
  provider: openai
  model: gpt-4o-mini
`)
	if err := SecretSet(home, cfgPath, "alpha", "llm", "sk-test-alpha"); err != nil {
		t.Fatalf("SecretSet alpha: %v", err)
	}
	if err := SecretSet(home, cfgPath, "beta", "llm", "sk-test-beta"); err != nil {
		t.Fatalf("SecretSet beta: %v", err)
	}

	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	bw := &blockWriter{started: make(chan struct{}), release: make(chan struct{})}
	exportDone := make(chan error, 1)
	go func() { exportDone <- a.ExportBotBundle("alpha", bw) }()
	select {
	case <-bw.started:
	case <-time.After(3 * time.Second):
		t.Fatal("export did not start writing")
	}

	stopped := make(chan error, 1)
	go func() { stopped <- a.StopBot("beta") }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("StopBot beta while alpha export blocked: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StopBot beta blocked by alpha bundle export")
	}

	close(bw.release)
	select {
	case err := <-exportDone:
		if err != nil {
			t.Fatalf("ExportBotBundle: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("export did not finish after release")
	}
}

type blockWriter struct {
	started chan struct{}
	release chan struct{}
}

func (w *blockWriter) Write(p []byte) (int, error) {
	select {
	case <-w.started:
	default:
		close(w.started)
		<-w.release
	}
	return len(p), nil
}

func TestStartMarksTelegramChannelFailure(t *testing.T) {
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
	defer tg.Close()

	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	writeTestBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
`)
	writeTestBot(t, home, "telegram-bad", `id: telegram-bad
llm:
  provider: openai
  model: gpt-4o-mini
telegram:
  enabled: true
  api_base_url: `+tg.URL+`
`)
	if err := SecretSet(home, cfgPath, "healthy", "llm", "sk-test-healthy"); err != nil {
		t.Fatalf("SecretSet healthy llm: %v", err)
	}
	if err := SecretSet(home, cfgPath, "telegram-bad", "llm", "sk-test-tg"); err != nil {
		t.Fatalf("SecretSet telegram-bad llm: %v", err)
	}
	if err := SecretSet(home, cfgPath, "telegram-bad", "telegram", "000000:invalid-token"); err != nil {
		t.Fatalf("SecretSet telegram token: %v", err)
	}

	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()

	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start should isolate telegram getMe failure: %v", err)
	}
	byID := botsByID(a.ListBots())
	if byID["healthy"].State != "running" {
		t.Fatalf("expected healthy running, got %+v", a.ListBots())
	}
	bad := byID["telegram-bad"]
	if bad.State != "failed" || strings.TrimSpace(bad.LastError) == "" {
		t.Fatalf("expected telegram-bad failed with reason, got %+v", bad)
	}
}

func TestRestartBotLeavesSiblingRunning(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	before := botsByID(a.ListBots())
	if before["alpha"].State != "running" || before["beta"].State != "running" {
		t.Fatalf("expected both bots running, got %+v", a.ListBots())
	}
	startedBeta := before["beta"].StartedAt

	if err := a.RestartBot("alpha"); err != nil {
		t.Fatalf("RestartBot alpha: %v", err)
	}
	after := botsByID(a.ListBots())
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

func TestRestartBotFailureMarksFailed(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	if err := a.Secrets().Delete("alpha", "llm"); err != nil {
		t.Fatalf("delete alpha secret: %v", err)
	}
	if err := a.RestartBot("alpha"); err == nil {
		t.Fatal("expected restart to fail after deleting llm secret")
	}
	after := botsByID(a.ListBots())
	if after["alpha"].State != "failed" || strings.TrimSpace(after["alpha"].LastError) == "" {
		t.Fatalf("expected alpha failed with reason, got %+v", after["alpha"])
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
}

func TestConcurrentStartStopRestart(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(n int) {
			defer func() { done <- struct{}{} }()
			id := "alpha"
			if n%2 == 1 {
				id = "beta"
			}
			for j := 0; j < 6; j++ {
				switch (n + j) % 3 {
				case 0:
					_ = a.StartBot(id)
				case 1:
					_ = a.StopBot(id)
				default:
					_ = a.RestartBot(id)
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	if err := a.RestartBot("alpha"); err != nil {
		t.Fatalf("final RestartBot alpha: %v", err)
	}
	if err := a.RestartBot("beta"); err != nil {
		t.Fatalf("final RestartBot beta: %v", err)
	}
	after := botsByID(a.ListBots())
	if after["alpha"].State != "running" || after["beta"].State != "running" {
		t.Fatalf("expected both bots running after concurrent ops, got %+v", a.ListBots())
	}
}

func startTwoHealthyBots(t *testing.T) *App {
	t.Helper()
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	writeTestBot(t, home, "alpha", `id: alpha
llm:
  provider: openai
  model: gpt-4o-mini
`)
	writeTestBot(t, home, "beta", `id: beta
llm:
  provider: openai
  model: gpt-4o-mini
`)
	if err := SecretSet(home, cfgPath, "alpha", "llm", "sk-test-alpha"); err != nil {
		t.Fatalf("SecretSet alpha: %v", err)
	}
	if err := SecretSet(home, cfgPath, "beta", "llm", "sk-test-beta"); err != nil {
		t.Fatalf("SecretSet beta: %v", err)
	}
	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		_ = a.Stop()
		t.Fatalf("Start: %v", err)
	}
	return a
}

func TestStartIsolatesBrokenBotConfigFile(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "bot.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	good := []byte("id: healthy\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := os.WriteFile(filepath.Join(home, "bot.d", "healthy.yaml"), good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bot.d", "broken.yaml"), []byte(":\nbad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SecretSet(home, cfgPath, "healthy", "llm", "sk-test-healthy"); err != nil {
		t.Fatalf("SecretSet: %v", err)
	}

	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New should succeed with one broken bot file: %v", err)
	}
	defer func() { _ = a.Stop() }()
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	byID := botsByID(a.ListBots())
	if byID["healthy"].State != "running" {
		t.Fatalf("expected healthy running, got %+v", a.ListBots())
	}
	broken := byID["broken"]
	if broken.State != "failed" || strings.TrimSpace(broken.LastError) == "" {
		t.Fatalf("expected broken bot config failed, got %+v", broken)
	}
}

func writeTestConfig(t *testing.T, cfgPath, home string) {
	t.Helper()
	raw := "home_dir: " + home + "\n"
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func writeTestBot(t *testing.T, home, id, body string) {
	t.Helper()
	dir := filepath.Join(home, "bot.d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir bot.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write bot %s: %v", id, err)
	}
}

func botsByID(list []BotInfo) map[string]BotInfo {
	out := make(map[string]BotInfo, len(list))
	for _, b := range list {
		out[b.ID] = b
	}
	return out
}
