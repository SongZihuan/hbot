package bots

import (
	"bytes"
	"context"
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

	// Streamed round-trip.
	var buf bytes.Buffer
	if err := ExportBundleToWriter(src, &buf); err != nil {
		t.Fatalf("ExportBundleToWriter: %v", err)
	}
	dst2 := t.TempDir()
	if err := ImportBundleFromReader(&buf, dst2); err != nil {
		t.Fatalf("ImportBundleFromReader: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst2, "manifest.json")); err != nil {
		t.Fatalf("expected manifest.json after streamed import: %v", err)
	}
}

func TestManagerFlockAndSingleBotLifecycle(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	m1 := NewManager()
	m2 := NewManager()

	if err := m1.Register("b1", dir1, nil); err != nil {
		t.Fatalf("m1.Register b1: %v", err)
	}
	if err := m1.Register("b2", dir2, nil); err != nil {
		t.Fatalf("m1.Register b2: %v", err)
	}
	defer func() { _ = m1.StopAll() }()

	if err := m2.Register("b1", dir1, nil); err == nil {
		t.Fatal("expected second Manager.Register on same dir to fail lock check")
	}

	ctx := context.Background()
	if err := m1.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	if !m1.IsRunning("b1") || !m1.IsRunning("b2") {
		t.Fatalf("expected b1 and b2 running, got %+v", m1.Statuses())
	}

	if err := m1.Stop("b1"); err != nil {
		t.Fatalf("Stop b1: %v", err)
	}
	if m1.IsRunning("b1") || !m1.IsRunning("b2") {
		t.Fatalf("expected only b2 running after stopping b1, got %+v", m1.Statuses())
	}

	// Lock for b1 must have been released.
	if err := m2.Register("b1", dir1, nil); err != nil {
		t.Fatalf("expected b1 lock released after Stop: %v", err)
	}
	_ = m2.StopAll()
}
