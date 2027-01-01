package botruntime_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestPushBotValidationAndMissingSecretsDoNotWriteDB(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	before, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
	if !ok {
		t.Fatal("expected alpha definition in state.db")
	}

	cases := []struct {
		name      string
		yaml      string
		wantParts []string
	}{
		{
			name: "invalid provider",
			yaml: "id: alpha\nllm:\n  provider: nope\n  model: x\n  api_key: ${secret.openai_key}\n",
		},
		{
			name: "removed secret_scope",
			yaml: "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  secret_scope: llm\n",
		},
		{
			name: "disallowed ref in system_prompt",
			yaml: "id: alpha\nsystem_prompt: \"leak ${secret.openai_key}\"\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n",
		},
		{
			name:      "missing secrets listed",
			yaml:      "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.missing_llm}\ntelegram:\n  enabled: true\n  token: ${secret.missing_tg}\n",
			wantParts: []string{"missing_llm", "missing_tg"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := rt.PushBot("alpha", []byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected push to fail for %s", tc.name)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("expected error %q to mention %q", err.Error(), part)
				}
			}
			after, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
			if !ok || after != before {
				t.Fatalf("rejected push modified state.db: before=%q after=%q", before, after)
			}
		})
	}

	after := botsByID(rt.ListBots())
	if after["alpha"].State != "running" || after["beta"].State != "running" {
		t.Fatalf("expected both bots still running after rejected pushes, got %+v", rt.ListBots())
	}
}

func TestPushBotOnNewBotStaysStoppedUntilStart(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "gamma", "openai_key", "sk-gamma-secret")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw := []byte("id: gamma\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("gamma", raw); err != nil {
		t.Fatalf("PushBot gamma: %v", err)
	}
	if st := botsByID(rt.ListBots())["gamma"].State; st != "stopped" {
		t.Fatalf("expected newly pushed bot to be stopped before start, got %q", st)
	}
	if err := rt.StartBot("gamma"); err != nil {
		t.Fatalf("StartBot gamma: %v", err)
	}
	if st := botsByID(rt.ListBots())["gamma"].State; st != "running" {
		t.Fatalf("expected bot running after StartBot, got %q", st)
	}
}

func TestPushBotRestartsOnlyTarget(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	before := botsByID(rt.ListBots())
	startedBeta := before["beta"].StartedAt
	raw := []byte("id: alpha\nsystem_prompt: pushed\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot alpha: %v", err)
	}

	after := botsByID(rt.ListBots())
	if after["alpha"].State != "running" {
		t.Fatalf("expected alpha running after push, got %+v", after["alpha"])
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
	if !after["beta"].StartedAt.Equal(startedBeta) {
		t.Fatalf("beta StartedAt changed across alpha push: before=%s after=%s", startedBeta, after["beta"].StartedAt)
	}
	got, err := rt.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot alpha: %v", err)
	}
	if got.SystemPrompt != "pushed" {
		t.Fatalf("expected pushed prompt, got %q", got.SystemPrompt)
	}
	dbYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
	if !ok || !strings.Contains(dbYAML, "system_prompt: pushed") || !strings.Contains(dbYAML, "${secret.openai_key}") {
		t.Fatalf("unexpected state.db definition: ok=%v yaml=%q", ok, dbYAML)
	}
}

func TestGetBotAndDBDoNotLeakSecrets(t *testing.T) {
	var logs bytes.Buffer
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-never-leak-alpha-999")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: &logs})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot: %v", err)
	}

	bc, err := rt.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	getRaw, err := config.MarshalBotYAML(bc)
	if err != nil {
		t.Fatalf("MarshalBotYAML: %v", err)
	}
	dbRaw, ok := readBotDefYAMLFromDB(t, home, "alpha")
	if !ok {
		t.Fatal("expected alpha definition in state.db")
	}
	for name, content := range map[string]string{
		"get":  string(getRaw),
		"db":   dbRaw,
		"logs": logs.String(),
	} {
		if strings.Contains(content, "sk-never-leak-alpha-999") {
			t.Fatalf("%s leaked secret value: %s", name, content)
		}
	}
	if !strings.Contains(string(getRaw), "${secret.openai_key}") || !strings.Contains(dbRaw, "${secret.openai_key}") {
		t.Fatalf("expected template ref preserved in get=%q db=%q", string(getRaw), dbRaw)
	}
}

func TestDeleteBotLeavesSiblingAndStateDir(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	stateDir := filepath.Join(rt.Config().HomeDir, "bots", "alpha")
	marker := filepath.Join(stateDir, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	startedBeta := botsByID(rt.ListBots())["beta"].StartedAt

	if err := rt.DeleteBot("alpha"); err != nil {
		t.Fatalf("DeleteBot alpha: %v", err)
	}
	after := botsByID(rt.ListBots())
	if _, ok := after["alpha"]; ok {
		t.Fatalf("expected alpha removed from list, got %+v", rt.ListBots())
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
	if !after["beta"].StartedAt.Equal(startedBeta) {
		t.Fatalf("beta StartedAt changed across alpha delete")
	}
	if _, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha"); ok {
		t.Fatal("expected alpha definition removed from state.db")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("runtime state should be kept: %v", err)
	}
}

func TestDeleteBotRejectsTraversalID(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	cfgPath := filepath.Join(rt.Config().HomeDir, "config.yaml")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.DeleteBot("../config"); err == nil {
		t.Fatal("expected traversal bot id to be rejected")
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("config.yaml should remain: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("traversal delete must not change config.yaml")
	}
}
