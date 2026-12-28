package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadAndResolvePriority(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client.yaml")
	if err := Save(path, Config{OpsURL: "https://file.example/", OpsToken: "tok-file"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 file, got info=%v err=%v", info, err)
	}

	_, gotURL, gotTok, err := ResolveOps(path, "", "")
	if err != nil || gotURL != "https://file.example" || gotTok != "tok-file" {
		t.Fatalf("file priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}

	t.Setenv(EnvOpsURL, "https://env.example/")
	t.Setenv(EnvOpsToken, "tok-env")
	_, gotURL, gotTok, err = ResolveOps(path, "", "")
	if err != nil || gotURL != "https://env.example" || gotTok != "tok-env" {
		t.Fatalf("env priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}

	_, gotURL, gotTok, err = ResolveOps(path, "https://flag.example/", "tok-flag")
	if err != nil || gotURL != "https://flag.example" || gotTok != "tok-flag" {
		t.Fatalf("flag priority mismatch: url=%q tok=%q err=%v", gotURL, gotTok, err)
	}
}
