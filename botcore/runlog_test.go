package botcore_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/botcore"
)

func TestNewSkipsRunLogWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	inst, err := botcore.New(botcore.Config{
		BotID:          "bot-a",
		DataDir:        dir,
		RunLogDisabled: true,
		LLM:            botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close() })

	if _, err := os.Stat(filepath.Join(dir, "runlog")); !os.IsNotExist(err) {
		t.Fatalf("disabled run log should not create runlog dir, err=%v", err)
	}
}

func TestRunLogRetainDaysSemantics(t *testing.T) {
	cfg := botcore.Config{BotID: "bot-a", DataDir: t.TempDir(), LLM: botcore.LLMConfig{Provider: "openai", Model: "m"}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.RunLogRetainDays != 30 {
		t.Fatalf("zero retain days should default to 30, got %d", cfg.RunLogRetainDays)
	}

	cfg.RunLogRetainDays = -1
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.RunLogRetainDays != -1 {
		t.Fatalf("negative retain days should mean keep forever, got %d", cfg.RunLogRetainDays)
	}
}
