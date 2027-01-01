package botruntime_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	_ "modernc.org/sqlite"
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
	for _, badID := range []string{"../config", "a.b", ".", ".."} {
		if err := rt.DeleteBot(badID); err == nil {
			t.Fatalf("DeleteBot(%q) should fail", badID)
		}
		if _, err := rt.GetBot(badID); err == nil {
			t.Fatalf("GetBot(%q) should fail", badID)
		}
		if err := rt.PushBot(badID, []byte("llm:\n  provider: openai\n  model: gpt-4o-mini\n")); err == nil {
			t.Fatalf("PushBot(%q) should fail", badID)
		}
		if err := rt.ExportBotBundle(badID, &bytes.Buffer{}); err == nil {
			t.Fatalf("ExportBotBundle(%q) should fail", badID)
		}
		if err := rt.ImportBotBundle(badID, &bytes.Buffer{}); err == nil {
			t.Fatalf("ImportBotBundle(%q) should fail", badID)
		}
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("config.yaml should remain: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("invalid bot id operations must not change config.yaml")
	}
}

func TestPushBotDBWriteFailureKeepsRunningBot(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	before := botsByID(rt.ListBots())["alpha"]
	if before.State != "running" {
		t.Fatalf("expected alpha running before push, got %+v", before)
	}
	oldYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
	if !ok {
		t.Fatal("expected alpha definition in state.db")
	}

	// 通过 SQLite 触发器稳定模拟写库失败，验证失败时不会停止正在运行的 Bot。
	dbPath := filepath.Join(rt.Config().HomeDir, "bots", "alpha", "state.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TRIGGER fail_bot_def_update BEFORE UPDATE ON bot_definitions BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	newRaw := []byte("id: alpha\nsystem_prompt: should-fail\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("alpha", newRaw); err == nil || !strings.Contains(err.Error(), "simulated write failure") {
		t.Fatalf("expected simulated write failure, got %v", err)
	}
	after := botsByID(rt.ListBots())["alpha"]
	if after.State != "running" {
		t.Fatalf("expected alpha to remain running after db write failure, got %+v", after)
	}
	if !after.StartedAt.Equal(before.StartedAt) {
		t.Fatalf("alpha StartedAt changed after failed push: before=%s after=%s", before.StartedAt, after.StartedAt)
	}
	gotYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
	if !ok || gotYAML != oldYAML {
		t.Fatalf("expected state.db definition unchanged, got ok=%v yaml=%q", ok, gotYAML)
	}
}

func TestCheckBotValidationAndDoesNotWriteDB(t *testing.T) {
	rt := startTwoHealthyBots(t)
	defer func() { _ = rt.Close() }()

	setTestSecret(t, rt.Config().HomeDir, "gamma", "openai_key", "sk-gamma-secret")

	beforeAlpha := botsByID(rt.ListBots())["alpha"]
	beforeYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha")
	if !ok {
		t.Fatal("expected alpha definition in state.db")
	}

	// 新 Bot 校验通过：不写 state.db，也不加入列表或启动。
	gammaRaw := []byte("id: gamma\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.CheckBot("gamma", gammaRaw); err != nil {
		t.Fatalf("expected valid gamma check to pass, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(rt.Config().HomeDir, "bots", "gamma", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("CheckBot must not create state.db for new bot, stat err=%v", err)
	}
	if _, exists := botsByID(rt.ListBots())["gamma"]; exists {
		t.Fatal("CheckBot must not register or start new bot")
	}

	// 已运行 Bot 校验通过：不改写 state.db，也不重启运行实例。
	updatedAlpha := []byte("id: alpha\nsystem_prompt: checked-only\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.CheckBot("alpha", updatedAlpha); err != nil {
		t.Fatalf("expected valid alpha check to pass, got %v", err)
	}
	if afterYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha"); !ok || afterYAML != beforeYAML {
		t.Fatalf("CheckBot modified state.db: before=%q after=%q", beforeYAML, afterYAML)
	}
	afterAlpha := botsByID(rt.ListBots())["alpha"]
	if afterAlpha.State != "running" || !afterAlpha.StartedAt.Equal(beforeAlpha.StartedAt) {
		t.Fatalf("CheckBot restarted alpha: before=%+v after=%+v", beforeAlpha, afterAlpha)
	}

	cases := []struct {
		name      string
		id        string
		yaml      string
		wantParts []string
	}{
		{
			name: "invalid bot id",
			id:   "bad.id",
			yaml: "llm:\n  provider: openai\n  model: gpt-4o-mini\n",
		},
		{
			name: "invalid provider",
			id:   "alpha",
			yaml: "id: alpha\nllm:\n  provider: nope\n  model: x\n  api_key: ${secret.openai_key}\n",
		},
		{
			name: "plaintext api_key rejected",
			id:   "alpha",
			yaml: "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: sk-plain\n",
		},
		{
			name: "disallowed secret ref",
			id:   "alpha",
			yaml: "id: alpha\nsystem_prompt: \"${secret.openai_key}\"\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n",
		},
		{
			name:      "missing secret listed",
			id:        "alpha",
			yaml:      "id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.missing_llm}\n",
			wantParts: []string{"missing_llm"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := rt.CheckBot(tc.id, []byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected CheckBot to fail for %s", tc.name)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("expected error %q to contain %q", err.Error(), part)
				}
			}
		})
	}

	if afterYAML, ok := readBotDefYAMLFromDB(t, rt.Config().HomeDir, "alpha"); !ok || afterYAML != beforeYAML {
		t.Fatalf("rejected CheckBot modified state.db: before=%q after=%q", beforeYAML, afterYAML)
	}
}
