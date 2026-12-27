package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveDefaultAndLoad(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)

	if err := SaveDefault(home, cfgPath, false); err != nil {
		t.Fatalf("SaveDefault: %v", err)
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600, got %o", perm)
	}

	// Refuse overwrite without force.
	if err := SaveDefault(home, cfgPath, false); err == nil {
		t.Fatal("expected error overwriting existing config without force")
	}

	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "default" || cfg.Bots[0].LLM.Provider != "openai" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
}
