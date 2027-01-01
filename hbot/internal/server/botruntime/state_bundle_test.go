package botruntime_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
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
