package botcore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewOpensEventLogDirByDefault(t *testing.T) {
	dir := t.TempDir()
	inst, err := New(Config{
		BotID:   "bot-a",
		DataDir: dir,
		LLM:     LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	info, err := os.Stat(filepath.Join(dir, "events"))
	if err != nil || !info.IsDir() {
		t.Fatalf("default event log dir missing: %v", err)
	}
}

func TestNewSkipsEventLogWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	inst, err := New(Config{
		BotID:            "bot-a",
		DataDir:          dir,
		EventLogDisabled: true,
		LLM:              LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if _, err := os.Stat(filepath.Join(dir, "events")); !os.IsNotExist(err) {
		t.Fatalf("disabled event log should not create events dir, err=%v", err)
	}
}

func TestEventLogRetainDaysSemantics(t *testing.T) {
	cfg := Config{BotID: "bot-a", DataDir: t.TempDir(), LLM: LLMConfig{Provider: "openai", Model: "m"}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.EventLogRetainDays != 30 {
		t.Fatalf("zero retain days should default to 30, got %d", cfg.EventLogRetainDays)
	}

	cfg.EventLogRetainDays = -1
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.EventLogRetainDays != -1 {
		t.Fatalf("negative retain days should mean keep forever, got %d", cfg.EventLogRetainDays)
	}
}
