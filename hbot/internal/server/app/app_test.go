package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	cases := []struct {
		name  string
		badID string
		setup func(t *testing.T, home, cfgPath string)
	}{
		{
			name:  "broken yaml config",
			badID: "broken",
			setup: func(t *testing.T, home, _ string) {
				t.Helper()
				writeTestBot(t, home, "broken", ":\nbad")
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
				writeTestBot(t, home, "telegram-bad", `id: telegram-bad
llm:
  provider: openai
  model: gpt-4o-mini
telegram:
  enabled: true
  api_base_url: `+tg.URL+`
`)
				if err := SecretSet(home, cfgPath, "telegram-bad", "llm", "sk-test-tg"); err != nil {
					t.Fatalf("SecretSet telegram-bad llm: %v", err)
				}
				if err := SecretSet(home, cfgPath, "telegram-bad", "telegram", "000000:invalid-token"); err != nil {
					t.Fatalf("SecretSet telegram token: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.yaml")
			writeTestConfig(t, cfgPath, home)
			writeTestBot(t, home, "healthy", `id: healthy
llm:
  provider: openai
  model: gpt-4o-mini
`)
			if err := SecretSet(home, cfgPath, "healthy", "llm", "sk-test-healthy"); err != nil {
				t.Fatalf("SecretSet healthy: %v", err)
			}
			tc.setup(t, home, cfgPath)

			a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
			if err != nil {
				t.Fatalf("New should succeed despite isolated bot failure: %v", err)
			}
			defer func() { _ = a.Stop() }()
			if err := a.Start(context.Background()); err != nil {
				t.Fatalf("Start should isolate %s failure: %v", tc.badID, err)
			}
			byID := botsByID(a.ListBots())
			if byID["healthy"].State != "running" {
				t.Fatalf("expected healthy running, got %+v", a.ListBots())
			}
			bad := byID[tc.badID]
			if bad.State != "failed" || strings.TrimSpace(bad.LastError) == "" {
				t.Fatalf("expected %s failed with reason, got %+v", tc.badID, bad)
			}
		})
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
