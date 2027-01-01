package botcore_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/botcore"
)

func TestNewSkipsEventLogWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	inst, err := botcore.New(botcore.Config{
		BotID:            "bot-a",
		DataDir:          dir,
		EventLogDisabled: true,
		LLM:              botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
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
	cfg := botcore.Config{BotID: "bot-a", DataDir: t.TempDir(), LLM: botcore.LLMConfig{Provider: "openai", Model: "m"}}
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
