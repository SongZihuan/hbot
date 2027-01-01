package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
)

func TestPushBotValidationFailureDoesNotWrite(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	path := filepath.Join(a.Config().HomeDir, "bot.d", "alpha.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read existing alpha.yaml: %v", err)
	}
	err = a.PushBot("alpha", []byte("id: alpha\nllm:\n  provider: nope\n  model: x\n"))
	if err == nil {
		t.Fatal("expected push validation to fail")
	}
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read alpha.yaml after rejected push: %v", err)
	}
	if string(afterRaw) != string(before) {
		t.Fatalf("invalid push must not overwrite %s", path)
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
	if _, err := os.Stat(filepath.Join(a.Config().HomeDir, "bot.d", "alpha.yaml")); err != nil {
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
	raw, err := app.MarshalBotYAML(bc)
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

	stateDir := filepath.Join(a.Config().HomeDir, "bots", "alpha")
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
	if _, err := os.Stat(filepath.Join(a.Config().HomeDir, "bot.d", "alpha.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected bot.d/alpha.yaml removed, stat=%v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("runtime state should be kept: %v", err)
	}
}

func TestDeleteBotRejectsTraversalID(t *testing.T) {
	a := startTwoHealthyBots(t)
	defer func() { _ = a.Stop() }()

	cfgPath := filepath.Join(a.Config().HomeDir, "config.yaml")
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
