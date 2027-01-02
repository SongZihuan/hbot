package botruntime_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestBundleExportImportRoundTrip(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()

	if err := os.MkdirAll(filepath.Join(src, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "manifest.json"), []byte(`{"bot_id":"b1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "state.db"), []byte("sqlite-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "memory", "notes.md"), []byte("# Notes\nhi"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 附属 WAL 与锁文件不得进入导出的状态包。
	if err := os.WriteFile(filepath.Join(src, ".lock"), []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "state.db-wal"), []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := botruntime.ExportBundleToWriter(src, &buf); err != nil {
		t.Fatalf("ExportBundleToWriter: %v", err)
	}
	staging := t.TempDir()
	if err := botruntime.ImportBundleFromReader(&buf, dst, staging); err != nil {
		t.Fatalf("ImportBundleFromReader: %v", err)
	}

	for _, rel := range []string{"manifest.json", "state.db", filepath.Join("memory", "notes.md")} {
		if _, err := os.Stat(filepath.Join(dst, rel)); err != nil {
			t.Fatalf("expected %s after import: %v", rel, err)
		}
	}
	for _, excluded := range []string{".lock", "state.db-wal"} {
		if _, err := os.Stat(filepath.Join(dst, excluded)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be excluded from bundle", excluded)
		}
	}
}

func TestBundleExportImportCarriesBotDefinition(t *testing.T) {
	srcHome := t.TempDir()
	srcCfg := filepath.Join(srcHome, "config.yaml")
	writeTestConfig(t, srcCfg, srcHome)
	setTestSecret(t, srcHome, "alpha", "openai_key", "sk-secret-bundle-value")

	srcRT, err := botruntime.New(botruntime.Options{HomeDir: srcHome, ConfigPath: srcCfg, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("src New: %v", err)
	}
	defer func() { _ = srcRT.Close() }()
	if err := srcRT.Start(context.Background()); err != nil {
		t.Fatalf("src Start: %v", err)
	}
	raw := []byte("id: alpha\nsystem_prompt: migrated\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := srcRT.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot alpha: %v", err)
	}
	if err := srcRT.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot alpha: %v", err)
	}

	beforeStart := botsByID(srcRT.ListBots())["alpha"].StartedAt
	var buf bytes.Buffer
	if err := srcRT.ExportBotBundle("alpha", &buf); err != nil {
		t.Fatalf("ExportBotBundle: %v", err)
	}
	if after := botsByID(srcRT.ListBots())["alpha"]; after.State != "running" || !after.StartedAt.After(beforeStart) {
		t.Fatalf("expected alpha stopped and restarted during export: before=%s after=%+v", beforeStart, after)
	}

	// 导入到一个从未见过 alpha 的全新服务端宿主目录。
	dstHome := t.TempDir()
	dstCfg := filepath.Join(dstHome, "config.yaml")
	writeTestConfig(t, dstCfg, dstHome)
	dstRT, err := botruntime.New(botruntime.Options{HomeDir: dstHome, ConfigPath: dstCfg, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("dst New: %v", err)
	}
	defer func() { _ = dstRT.Close() }()

	if err := dstRT.ImportBotBundle("alpha", &buf); err != nil {
		t.Fatalf("ImportBotBundle: %v", err)
	}
	if st := botsByID(dstRT.ListBots())["alpha"].State; st != "stopped" {
		t.Fatalf("expected unmanaged imported bot to remain stopped, got %q", st)
	}
	got, err := dstRT.GetBot("alpha")
	if err != nil {
		t.Fatalf("dst GetBot alpha: %v", err)
	}
	if got.SystemPrompt != "migrated" || got.LLM.APIKey != "${secret.openai_key}" {
		t.Fatalf("unexpected imported definition: %+v", got)
	}
	yamlBytes, err := config.MarshalBotYAML(got)
	if err != nil {
		t.Fatalf("MarshalBotYAML: %v", err)
	}
	if strings.Contains(string(yamlBytes), "sk-secret-bundle-value") {
		t.Fatalf("imported definition leaked secret: %s", string(yamlBytes))
	}
}

func TestImportBundleRejectsInvalidOrMissingDefinitionWithoutReplacingExisting(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-keep-alpha")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	raw := []byte("id: alpha\nsystem_prompt: original\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("alpha", raw); err != nil {
		t.Fatalf("PushBot: %v", err)
	}
	if err := rt.StartBot("alpha"); err != nil {
		t.Fatalf("StartBot: %v", err)
	}

	// 构造不含 state.db 定义的状态包。
	noDefDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(noDefDir, "manifest.json"), []byte(`{"bot_id":"alpha"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var noDefBuf bytes.Buffer
	if err := botruntime.ExportBundleToWriter(noDefDir, &noDefBuf); err != nil {
		t.Fatal(err)
	}
	if err := rt.ImportBotBundle("alpha", &noDefBuf); err == nil {
		t.Fatal("expected import without bot definition to fail")
	}
	if st := botsByID(rt.ListBots())["alpha"].State; st == "running" {
		t.Fatalf("expected alpha not restarted with old definition after failed import, got %q", st)
	}
	got, err := rt.GetBot("alpha")
	if err != nil || got.SystemPrompt != "original" {
		t.Fatalf("expected original definition preserved on disk, got=%+v err=%v", got, err)
	}

	// 构造定义 YAML 损坏的状态包。
	badDefDir := t.TempDir()
	writeRawBotDefDB(t, badDefDir, "alpha", ":\nbad")
	var badDefBuf bytes.Buffer
	if err := botruntime.ExportBundleToWriter(filepath.Join(badDefDir, "bots", "alpha"), &badDefBuf); err != nil {
		t.Fatal(err)
	}
	if err := rt.ImportBotBundle("alpha", &badDefBuf); err == nil {
		t.Fatal("expected import with broken bot definition to fail")
	}
	got, err = rt.GetBot("alpha")
	if err != nil || got.SystemPrompt != "original" {
		t.Fatalf("expected original definition preserved after broken import, got=%+v err=%v", got, err)
	}
}

func TestImportBundleRejectsLeftoverBackup(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.yaml")
	writeTestConfig(t, cfgPath, home)
	setTestSecret(t, home, "alpha", "openai_key", "sk-stage-alpha")

	rt, err := botruntime.New(botruntime.Options{HomeDir: home, ConfigPath: cfgPath, LogWriter: io.Discard})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = rt.Close() }()

	origRaw := []byte("id: alpha\nsystem_prompt: original\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := rt.PushBot("alpha", origRaw); err != nil {
		t.Fatalf("PushBot orig: %v", err)
	}
	var updatedBuf bytes.Buffer
	updatedDir := t.TempDir()
	writeRawBotDefDB(t, updatedDir, "alpha", "id: alpha\nsystem_prompt: updated\nllm:\n  provider: openai\n  model: gpt-4o-mini\n  api_key: ${secret.openai_key}\n")
	if err := botruntime.ExportBundleToWriter(filepath.Join(updatedDir, "bots", "alpha"), &updatedBuf); err != nil {
		t.Fatal(err)
	}
	updatedBytes := updatedBuf.Bytes()

	botDir := filepath.Join(home, "bots", "alpha")
	stagingDir := filepath.Join(home, "data", "import-staging")
	backupDir := filepath.Join(stagingDir, "alpha.backup")
	markerPath := filepath.Join(backupDir, "marker.txt")
	const markerContent = "leftover-backup-data"

	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, []byte(markerContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 原目录与遗留备份并存时，导入必须被拒绝，且原定义与备份均保持不变。
	err = rt.ImportBotBundle("alpha", bytes.NewReader(updatedBytes))
	if err == nil {
		t.Fatal("expected import to fail when leftover backup exists")
	}
	if !strings.Contains(err.Error(), backupDir) {
		t.Fatalf("expected error to contain backup path %q, got %q", backupDir, err.Error())
	}
	got, getErr := rt.GetBot("alpha")
	if getErr != nil || got.SystemPrompt != "original" {
		t.Fatalf("expected original definition unchanged, got=%+v err=%v", got, getErr)
	}
	markerGot, readErr := os.ReadFile(markerPath)
	if readErr != nil || string(markerGot) != markerContent {
		t.Fatalf("expected leftover backup untouched, got=%q err=%v", string(markerGot), readErr)
	}

	// 原目录不存在而遗留备份存在时，也不得自动恢复，直接报错并保持现状。
	movedOut := filepath.Join(t.TempDir(), "alpha-moved-out")
	if err := os.Rename(botDir, movedOut); err != nil {
		t.Fatal(err)
	}
	err = rt.ImportBotBundle("alpha", bytes.NewReader(updatedBytes))
	if err == nil {
		t.Fatal("expected import to fail when orphan backup exists")
	}
	if !strings.Contains(err.Error(), backupDir) {
		t.Fatalf("expected error to contain backup path %q, got %q", backupDir, err.Error())
	}
	if _, statErr := os.Stat(botDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected bot dir not auto-restored, stat err=%v", statErr)
	}
	markerGot, readErr = os.ReadFile(markerPath)
	if readErr != nil || string(markerGot) != markerContent {
		t.Fatalf("expected orphan backup untouched, got=%q err=%v", string(markerGot), readErr)
	}
}
