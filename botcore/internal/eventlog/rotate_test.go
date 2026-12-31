package eventlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDailyWriterRotatesAcrossMidnight(t *testing.T) {
	dir := t.TempDir()
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 31, 23, 59, 0, 0, loc)
	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	if _, err := w.Write([]byte("{\"event\":\"before\"}\n")); err != nil {
		t.Fatalf("write before midnight: %v", err)
	}
	now = time.Date(2027, 1, 1, 0, 0, 1, 0, loc)
	if _, err := w.Write([]byte("{\"event\":\"after\"}\n")); err != nil {
		t.Fatalf("write after midnight: %v", err)
	}

	before := filepath.Join(dir, "2026-12-31.jsonl")
	after := filepath.Join(dir, "2027-01-01.jsonl")
	gotBefore, err := os.ReadFile(before)
	if err != nil {
		t.Fatalf("read before file: %v", err)
	}
	gotAfter, err := os.ReadFile(after)
	if err != nil {
		t.Fatalf("read after file: %v", err)
	}
	if string(gotBefore) != "{\"event\":\"before\"}\n" {
		t.Fatalf("before file = %q", gotBefore)
	}
	if string(gotAfter) != "{\"event\":\"after\"}\n" {
		t.Fatalf("after file = %q", gotAfter)
	}
}

func TestDailyWriterCleansExpiredFilesOnOpenAndRotate(t *testing.T) {
	dir := t.TempDir()
	loc := time.UTC
	now := time.Date(2027, 1, 31, 12, 0, 0, 0, loc)
	expired := filepath.Join(dir, "2026-12-31.jsonl")
	keep := filepath.Join(dir, "2027-01-02.jsonl")
	if err := os.WriteFile(expired, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("expired file should be removed on open, stat err=%v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("in-retention file should stay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatalf("non-jsonl file should stay: %v", err)
	}

	now = time.Date(2027, 2, 2, 0, 0, 1, 0, loc)
	if _, err := w.Write([]byte("{\"event\":\"rotate\"}\n")); err != nil {
		t.Fatalf("write after retain window: %v", err)
	}
	if _, err := os.Stat(keep); !os.IsNotExist(err) {
		t.Fatalf("file that expired after rotate should be removed, stat err=%v", err)
	}
}

func TestDailyWriterKeepsForeverWhenRetainDaysNegative(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "2020-01-01.jsonl")
	if err := os.WriteFile(old, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: -1,
		now:        func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("negative retain days should keep old files: %v", err)
	}
}
