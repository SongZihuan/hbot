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

	_, gotURL, gotTok, err := clientcfg.ResolveOps(path, "", "")
	if err != nil || gotURL != "https://file.example" || gotTok != "tok-file" {
		t.Fatalf("file priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}

	t.Setenv(clientcfg.EnvOpsURL, "https://env.example/")
	t.Setenv(clientcfg.EnvOpsToken, "tok-env")
	_, gotURL, gotTok, err = clientcfg.ResolveOps(path, "", "")
	if err != nil || gotURL != "https://env.example" || gotTok != "tok-env" {
		t.Fatalf("env priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}

	_, gotURL, gotTok, err = clientcfg.ResolveOps(path, "https://flag.example/", "tok-flag")
	if err != nil || gotURL != "https://flag.example" || gotTok != "tok-flag" {
		t.Fatalf("flag priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}
}
