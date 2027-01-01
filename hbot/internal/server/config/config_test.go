package config

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveDefaultAndLoad(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)

	if err := SaveDefault(home, cfgPath, false); err != nil {
		t.Fatalf("SaveDefault: %v", err)
	}
	for _, p := range []string{
		cfgPath,
		filepath.Join(home, "keys", "secret.master"),
		filepath.Join(home, "keys", "secret.private"),
	} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected %s 0600, got %o", p, perm)
		}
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
	if cfg.Bots[0].LLM.SecretScope != "llm" || cfg.Bots[0].Telegram.SecretScope != "telegram" {
		t.Fatalf("unexpected secret scopes: %+v", cfg.Bots[0])
	}
	if cfg.Bots[0].IRC.SecretScope != "irc" {
		t.Fatalf("unexpected irc secret scope: %+v", cfg.Bots[0].IRC)
	}
	if cfg.SecretDBPath() != filepath.Join(home, "data", "secret.db") {
		t.Fatalf("unexpected SecretDBPath: %s", cfg.SecretDBPath())
	}
	if _, err := os.Stat(BotConfigPath(home, "default")); err != nil {
		t.Fatalf("expected bot.d/default.yaml: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if strings.Contains(string(raw), "bots:") {
		t.Fatalf("new config.yaml should not embed bots, got %s", raw)
	}
}

func TestLoadEventLogConfig(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	raw := `home_dir: ` + home + `
bots:
  - id: default
    event_log_retain_days: -1
    event_log_disabled: true
    llm:
      provider: openai
      model: gpt-4o-mini
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Bots[0].EventLogRetainDays != -1 || !cfg.Bots[0].EventLogDisabled {
		t.Fatalf("unexpected event log config: %+v", cfg.Bots[0])
	}
}

func TestLoadIRCConfigRequiresAddrAndNick(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	raw := `home_dir: ` + home + `
bots:
  - id: default
    llm:
      provider: openai
      model: gpt-4o-mini
    irc:
      enabled: true
      nick: hbot
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load should isolate invalid bot config: %v", err)
	}
	if len(cfg.Bots) != 0 {
		t.Fatalf("invalid irc bot must not load, got %+v", cfg.Bots)
	}
	if strings.TrimSpace(cfg.BotErrors["default"]) == "" {
		t.Fatalf("expected bot error for irc.enabled without addr, got %+v", cfg.BotErrors)
	}

	raw = `home_dir: ` + home + `
bots:
  - id: default
    llm:
      provider: openai
      model: gpt-4o-mini
    irc:
      enabled: true
      addr: 127.0.0.1:6667
      nick: hbot
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err = Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Bots[0].IRC.Enabled || cfg.Bots[0].IRC.Addr != "127.0.0.1:6667" || cfg.Bots[0].IRC.SecretScope != "irc" {
		t.Fatalf("unexpected irc config: %+v", cfg.Bots[0].IRC)
	}
}

func TestLoadIgnoresLegacyStarterClockField(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	raw := `home_dir: ` + home + `
bots:
  - id: default
    llm:
      provider: openai
      model: gpt-4o-mini
    starter:
      clock: true
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("expected legacy starter.clock field ignored without error, got %v", err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "default" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
}

func TestLoadAllowsEmptyBots(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	raw := `home_dir: ` + home + `
server:
  ops_addr: 127.0.0.1:9090
bots: []
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load empty bots: %v", err)
	}
	if len(cfg.Bots) != 0 {
		t.Fatalf("expected empty bots, got %+v", cfg.Bots)
	}
	if cfg.Server.OpsAddr != "127.0.0.1:9090" {
		t.Fatalf("unexpected ops_addr: %q", cfg.Server.OpsAddr)
	}
}

func TestLoadBotDirAndIsolateBrokenFile(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.MkdirAll(BotConfigDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	good := []byte("id: alpha\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := os.WriteFile(BotConfigPath(home, "alpha"), good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BotConfigPath(home, "broken"), []byte(":\n  - bad"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load should succeed despite one broken bot file: %v", err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "alpha" {
		t.Fatalf("expected only alpha loaded, got %+v", cfg.Bots)
	}
	if strings.TrimSpace(cfg.BotErrors["broken"]) == "" {
		t.Fatalf("expected broken bot error, got %+v", cfg.BotErrors)
	}
}

func TestLoadLegacyBotsInConfigYAML(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	raw := `home_dir: ` + home + `
bots:
  - id: default
    llm:
      provider: openai
      model: gpt-4o-mini
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("legacy Load: %v", err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].ID != "default" {
		t.Fatalf("expected legacy bot to load, got %+v", cfg.Bots)
	}
}

func TestLoadBotFileAcceptsQuotedNumbers(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(BotConfigDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte("id: alpha\nmax_steps: \"32\"\nllm:\n  provider: openai\n  model: gpt-4o-mini\n")
	if err := os.WriteFile(BotConfigPath(home, "alpha"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].MaxSteps != 32 {
		t.Fatalf("expected quoted max_steps to load, got %+v errors=%+v", cfg.Bots, cfg.BotErrors)
	}
}

func TestLoadFailsWhenBotDirIsNotDirectory(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, DefaultConfigFileName)
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BotConfigDir(home), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home, cfgPath); err == nil {
		t.Fatal("expected Load to fail when bot.d is not a directory")
	}
}

func TestEnsureSecretKeysEnvOverride(t *testing.T) {
	home := t.TempDir()
	mk := make([]byte, secretKeySize)
	pk := make([]byte, secretKeySize)
	for i := range mk {
		mk[i] = byte(i + 1)
		pk[i] = byte(i + 101)
	}
	t.Setenv(EnvSecretMasterKey, hex.EncodeToString(mk))
	t.Setenv(EnvSecretPrivateKey, hex.EncodeToString(pk))

	gotM, gotP, err := EnsureSecretKeys(home)
	if err != nil {
		t.Fatalf("EnsureSecretKeys: %v", err)
	}
	if hex.EncodeToString(gotM) != hex.EncodeToString(mk) || hex.EncodeToString(gotP) != hex.EncodeToString(pk) {
		t.Fatal("expected env override keys to be returned")
	}
}
