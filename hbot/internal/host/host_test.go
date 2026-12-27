package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundleExportImportRoundTrip(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	archive := filepath.Join(t.TempDir(), "bot.tar.gz")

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
	if err := os.WriteFile(filepath.Join(src, "workboard.json"), []byte(`{"items":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "clock.json"), []byte(`{"alarms":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Sidecars and locks must NOT be exported.
	if err := os.WriteFile(filepath.Join(src, ".lock"), []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "state.db-wal"), []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ExportBundle(src, archive); err != nil {
		t.Fatalf("ExportBundle: %v", err)
	}
	if err := ImportBundle(archive, dst); err != nil {
		t.Fatalf("ImportBundle: %v", err)
	}

	for _, rel := range []string{"manifest.json", "state.db", "workboard.json", "clock.json", filepath.Join("memory", "notes.md")} {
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

func TestManagerFlockGuard(t *testing.T) {
	dir := t.TempDir()
	m1 := NewManager()
	m2 := NewManager()

	if err := m1.Register("b1", dir, nil); err != nil {
		t.Fatalf("m1.Register: %v", err)
	}
	defer func() {
		// Release lock directly since instance is nil in this unit test.
		m1.mu.Lock()
		for _, b := range m1.bots {
			_ = b.lock.Unlock()
		}
		m1.mu.Unlock()
	}()

	if err := m2.Register("b1", dir, nil); err == nil {
		t.Fatal("expected second Manager.Register on same dir to fail lock check")
	}
}
