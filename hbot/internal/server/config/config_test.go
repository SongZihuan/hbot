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

	// 不应再创建 bot.d 目录。
	if _, err := os.Stat(filepath.Join(home, "bot.d")); !os.IsNotExist(err) {
		t.Fatalf("expected no bot.d directory, stat=%v", err)
	}

	cfg, err := servercfg.Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.OpsAddr != servercfg.DefaultOpsAddr {
		t.Fatalf("unexpected ops_addr: %q", cfg.Server.OpsAddr)
	}
	if cfg.SecretDBPath() != filepath.Join(home, "data", "secret.db") {
		t.Fatalf("unexpected SecretDBPath: %s", cfg.SecretDBPath())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if strings.Contains(string(raw), "bots:") {
		t.Fatalf("config.yaml must not contain bots, got %s", raw)
	}
}

func TestLoadRejectsUnknownFieldsAndMultiDoc(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "top-level bots",
			raw:  "home_dir: /tmp\nbots:\n  - id: legacy\n",
		},
		{
			name: "unknown top-level field",
			raw:  "home_dir: /tmp\nunknown_field: 1\n",
		},
		{
			name: "unknown server field",
			raw:  "home_dir: /tmp\nserver:\n  ops_addr: 127.0.0.1:8788\n  extra: true\n",
		},
		{
			name: "multiple yaml documents",
			raw:  "home_dir: /tmp\n---\nhome_dir: /tmp2\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, servercfg.DefaultConfigFileName)
			if err := os.WriteFile(cfgPath, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := servercfg.Load(home, cfgPath); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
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
