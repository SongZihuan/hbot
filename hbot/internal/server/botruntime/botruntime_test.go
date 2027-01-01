package botruntime_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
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

func startTwoHealthyBots(t *testing.T) *botruntime.Runtime {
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
	setTestSecret(t, home, "alpha", "llm", "sk-test-alpha")
	setTestSecret(t, home, "beta", "llm", "sk-test-beta")
	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := rt.Start(context.Background()); err != nil {
		_ = rt.Close()
		t.Fatalf("Start: %v", err)
	}
	return rt
}

func TestStartIsolatesBrokenBotConfigFile(t *testing.T) {
	cases := []struct {
		name  string
		badID string
		setup func(t *testing.T, home string)
	}{
		{
			name:  "broken yaml config",
			badID: "broken",
			setup: func(t *testing.T, home string) {
				t.Helper()
				writeTestBot(t, home, "broken", ":\nbad")
			},
		},
		{
			name:  "telegram auth failure",
			badID: "telegram-bad",
			setup: func(t *testing.T, home string) {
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
				setTestSecret(t, home, "telegram-bad", "llm", "sk-test-tg")
				setTestSecret(t, home, "telegram-bad", "telegram", "000000:invalid-token")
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
			setTestSecret(t, home, "healthy", "llm", "sk-test-healthy")
			tc.setup(t, home)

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

func botsByID(list []opsproto.BotInfo) map[string]opsproto.BotInfo {
	out := make(map[string]opsproto.BotInfo, len(list))
	for _, b := range list {
		out[b.ID] = b
	}
	return out
}
