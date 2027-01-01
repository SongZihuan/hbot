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
	// Sidecars and locks must NOT be exported.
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
	if err := botruntime.ImportBundleFromReader(&buf, dst); err != nil {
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

	var buf bytes.Buffer
	if err := srcRT.ExportBotBundle("alpha", &buf); err != nil {
		t.Fatalf("ExportBotBundle: %v", err)
	}

	// Import into a brand-new server home that has never seen alpha.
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
