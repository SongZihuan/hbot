package config_test

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	servercfg "github.com/SongZihuan/hbot/hbot/internal/server/config"
)

const testSecretKeySize = 32

func TestSaveDefaultAndLoad(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, servercfg.DefaultConfigFileName)

	if err := servercfg.SaveDefault(home, cfgPath, servercfg.SaveCreateOnly); err != nil {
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
	if err := servercfg.SaveDefault(home, cfgPath, servercfg.SaveCreateOnly); err == nil {
		t.Fatal("expected error overwriting existing config without force")
	}

	cfg, err := servercfg.Load(home, cfgPath)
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
	if _, err := os.Stat(servercfg.BotConfigPath(home, "default")); err != nil {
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

func TestLoadIRCConfigRequiresAddrAndNick(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, servercfg.DefaultConfigFileName)
	if err := os.WriteFile(cfgPath, []byte("home_dir: "+home+"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.MkdirAll(servercfg.BotConfigDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	botRaw := `id: default
llm:
  provider: openai
  model: gpt-4o-mini
irc:
  enabled: true
  nick: hbot
`
	if err := os.WriteFile(servercfg.BotConfigPath(home, "default"), []byte(botRaw), 0o600); err != nil {
		t.Fatalf("write bot config: %v", err)
	}
	cfg, err := servercfg.Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load should isolate invalid bot config: %v", err)
	}
	if len(cfg.Bots) != 0 {
		t.Fatalf("invalid irc bot must not load, got %+v", cfg.Bots)
	}
	if strings.TrimSpace(cfg.BotErrors["default"]) == "" {
		t.Fatalf("expected bot error for irc.enabled without addr, got %+v", cfg.BotErrors)
	}

	botRaw = `id: default
llm:
  provider: openai
  model: gpt-4o-mini
irc:
  enabled: true
  addr: 127.0.0.1:6667
  nick: hbot
`
	if err := os.WriteFile(servercfg.BotConfigPath(home, "default"), []byte(botRaw), 0o600); err != nil {
		t.Fatalf("write bot config: %v", err)
	}
	cfg, err = servercfg.Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Bots[0].IRC.Enabled || cfg.Bots[0].IRC.Addr != "127.0.0.1:6667" || cfg.Bots[0].IRC.SecretScope != "irc" {
		t.Fatalf("unexpected irc config: %+v", cfg.Bots[0].IRC)
	}
}

func TestEnsureSecretKeysEnvOverride(t *testing.T) {
	home := t.TempDir()
	mk := make([]byte, testSecretKeySize)
	pk := make([]byte, testSecretKeySize)
	for i := range mk {
		mk[i] = byte(i + 1)
		pk[i] = byte(i + 101)
	}
	t.Setenv(servercfg.EnvSecretMasterKey, hex.EncodeToString(mk))
	t.Setenv(servercfg.EnvSecretPrivateKey, hex.EncodeToString(pk))

	gotM, gotP, err := servercfg.EnsureSecretKeys(home)
	if err != nil {
		t.Fatalf("EnsureSecretKeys: %v", err)
	}
	if hex.EncodeToString(gotM) != hex.EncodeToString(mk) || hex.EncodeToString(gotP) != hex.EncodeToString(pk) {
		t.Fatal("expected env override keys to be returned")
	}
}
