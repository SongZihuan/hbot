package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
)

func TestSaveLoadAndResolvePriority(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.yaml")
	if err := clientcfg.Save(path, clientcfg.Config{OpsURL: "https://file.example/", OpsToken: "tok-file"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 file, got info=%v err=%v", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, "ops_url:") || !strings.Contains(content, "ops_token:") {
		t.Fatalf("expected ops_url and ops_token in client.yaml, got:\n%s", content)
	}
	if strings.Contains(content, "irc:") {
		t.Fatalf("expected no irc section in client.yaml, got:\n%s", content)
	}

	resolved, err := clientcfg.ResolveOps(path, "", "")
	if err != nil || resolved.URL != "https://file.example" || resolved.Token != "tok-file" {
		t.Fatalf("file priority mismatch: url=%q tok=%q err=%v", resolved.URL, resolved.Token, err)
	}

	t.Setenv(clientcfg.EnvOpsURL, "https://env.example/")
	t.Setenv(clientcfg.EnvOpsToken, "tok-env")
	resolved, err = clientcfg.ResolveOps(path, "", "")
	if err != nil || resolved.URL != "https://env.example" || resolved.Token != "tok-env" {
		t.Fatalf("env priority mismatch: url=%q tok=%q err=%v", resolved.URL, resolved.Token, err)
	}

	resolved, err = clientcfg.ResolveOps(path, "https://flag.example/", "tok-flag")
	if err != nil || resolved.URL != "https://flag.example" || resolved.Token != "tok-flag" {
		t.Fatalf("flag priority mismatch: url=%q tok=%q err=%v", resolved.URL, resolved.Token, err)
	}
}

func TestLoadRejectsUnknownFieldsAndMultiDoc(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "unknown field",
			raw:  "ops_url: https://ops.example\nextra_field: bad\n",
		},
		{
			name: "multiple yaml documents",
			raw:  "ops_url: https://ops.example\n---\nops_url: https://other.example\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "client.yaml")
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := clientcfg.Load(path); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}
