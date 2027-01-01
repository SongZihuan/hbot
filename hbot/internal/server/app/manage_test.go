package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPushBotValidationFailureDoesNotWrite(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	path := filepath.Join(a.cfg.HomeDir, "bot.d", "alpha.yaml")
	err := a.PushBot("alpha", []byte("id: alpha\nllm:\n  provider: nope\n  model: x\n"))
	if err == nil {
		t.Fatal("expected push validation to fail")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("invalid push must not write %s, stat=%v", path, statErr)
	}
	after := botsByID(a.ListBots())
	if after["alpha"].State != "running" || after["beta"].State != "running" {
		t.Fatalf("expected both bots still running after rejected push, got %+v", a.ListBots())
	}
}

func TestPushBotRestartsOnlyTarget(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	before := botsByID(a.ListBots())
	startedBeta := before["beta"].StartedAt
	raw := []byte("id: alpha\nsystem_prompt: pushed\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := a.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot alpha: %v", err)
	}

	after := botsByID(a.ListBots())
	if after["alpha"].State != "running" {
		t.Fatalf("expected alpha running after push, got %+v", after["alpha"])
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
	if !after["beta"].StartedAt.Equal(startedBeta) {
		t.Fatalf("beta StartedAt changed across alpha push: before=%s after=%s", startedBeta, after["beta"].StartedAt)
	}
	got, err := a.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot alpha: %v", err)
	}
	if got.SystemPrompt != "pushed" {
		t.Fatalf("expected pushed prompt, got %q", got.SystemPrompt)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.HomeDir, "bot.d", "alpha.yaml")); err != nil {
		t.Fatalf("expected bot.d/alpha.yaml after push: %v", err)
	}
}

func TestGetBotDoesNotLeakSecrets(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	bc, err := a.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	raw, err := MarshalBotYAML(bc)
	if err != nil {
		t.Fatalf("MarshalBotYAML: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, "sk-test-alpha") || strings.Contains(text, "sk-test-beta") {
		t.Fatalf("get leaked secret value: %s", text)
	}
	if !strings.Contains(text, "id: alpha") {
		t.Fatalf("expected alpha definition, got %s", text)
	}
}

func TestDeleteBotLeavesSiblingAndStateDir(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	stateDir := filepath.Join(a.cfg.HomeDir, "bots", "alpha")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stateDir, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.PushBot("alpha", []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")); err != nil {
		t.Fatalf("PushBot alpha: %v", err)
	}
	startedBeta := botsByID(a.ListBots())["beta"].StartedAt

	if err := a.DeleteBot("alpha"); err != nil {
		t.Fatalf("DeleteBot alpha: %v", err)
	}
	after := botsByID(a.ListBots())
	if _, ok := after["alpha"]; ok {
		t.Fatalf("expected alpha removed from list, got %+v", a.ListBots())
	}
	if after["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", after["beta"])
	}
	if !after["beta"].StartedAt.Equal(startedBeta) {
		t.Fatalf("beta StartedAt changed across alpha delete")
	}
	if _, err := os.Stat(filepath.Join(a.cfg.HomeDir, "bot.d", "alpha.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected bot.d/alpha.yaml removed, stat=%v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("runtime state should be kept: %v", err)
	}
}

func TestDeleteBotRejectsTraversalID(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	cfgPath := filepath.Join(a.cfg.HomeDir, "config.yaml")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBot("../config"); err == nil {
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

func TestDeleteFailedBotRemovesListEntry(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "bot.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bot.d", "broken.yaml"), []byte(":\nbad"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(RunOptions{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = a.Stop() }()
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := a.DeleteBot("broken"); err != nil {
		t.Fatalf("DeleteBot broken: %v", err)
	}
	if _, ok := botsByID(a.ListBots())["broken"]; ok {
		t.Fatalf("deleted failed bot still listed: %+v", a.ListBots())
	}
	if err := a.DeleteBot("broken"); err == nil {
		t.Fatal("second delete should report unknown bot")
	}
}

func TestStartBotAfterDeleteDoesNotRevive(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	if err := a.DeleteBot("alpha"); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	if err := a.StartBot("alpha"); err == nil {
		t.Fatal("expected start after delete to fail")
	}
	if err := a.RestartBot("alpha"); err == nil {
		t.Fatal("expected restart after delete to fail")
	}
	if botsByID(a.ListBots())["beta"].State != "running" {
		t.Fatalf("expected beta still running, got %+v", a.ListBots())
	}
}

func TestListBotsConcurrentWithPushDelete(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_ = a.ListBots()
		}
	}()
	raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := a.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := a.DeleteBot("alpha"); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	<-done
}

func TestPushBotOverridesLegacyConfig(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	raw := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o\n")
	if err := a.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	got, err := a.GetBot("alpha")
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	if got.LLM.Model != "gpt-4o" {
		t.Fatalf("bot.d should override legacy config.yaml, got model %q", got.LLM.Model)
	}
}
