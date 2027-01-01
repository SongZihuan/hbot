package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestLoadDefaultsOpsAddrWhenOmitted(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "omitted",
			yaml: "home_dir: PLACEHOLDER\n",
			want: config.DefaultOpsAddr,
		},
		{
			name: "whitespace",
			yaml: "home_dir: PLACEHOLDER\nserver:\n  ops_addr: \"   \"\n",
			want: config.DefaultOpsAddr,
		},
		{
			name: "custom",
			yaml: "home_dir: PLACEHOLDER\nserver:\n  ops_addr: 127.0.0.1:9999\n",
			want: "127.0.0.1:9999",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, config.DefaultConfigFileName)
			body := strings.ReplaceAll(tc.yaml, "PLACEHOLDER", home)
			if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			cfg, err := config.Load(home, cfgPath)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Server.OpsAddr != tc.want {
				t.Fatalf("got Server.OpsAddr = %q, want %q", cfg.Server.OpsAddr, tc.want)
			}
		})
	}
}

func TestSaveDefaultWritesDefaultOpsAddr(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, config.DefaultConfigFileName)

	if err := config.SaveDefault(home, cfgPath, false); err != nil {
		t.Fatalf("SaveDefault: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	wantLine := "ops_addr: " + config.DefaultOpsAddr
	if !strings.Contains(string(raw), wantLine) {
		t.Fatalf("expected config.yaml to contain %q, got:\n%s", wantLine, string(raw))
	}
	cfg, err := config.Load(home, cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.OpsAddr != config.DefaultOpsAddr {
		t.Fatalf("got Server.OpsAddr = %q, want %q", cfg.Server.OpsAddr, config.DefaultOpsAddr)
	}
}
