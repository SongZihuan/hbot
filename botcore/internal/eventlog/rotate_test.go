package eventlog

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type partialFile struct {
	data      []byte
	failAfter int
}

func (f *partialFile) Write(p []byte) (int, error) {
	n := f.failAfter
	if n > len(p) {
		n = len(p)
	}
	f.data = append(f.data, p[:n]...)
	return n, errors.New("disk full")
}

func (f *partialFile) Close() error { return nil }

func (f *partialFile) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		return offset, nil
	case io.SeekCurrent:
		return int64(len(f.data)) + offset, nil
	case io.SeekEnd:
		return int64(len(f.data)) + offset, nil
	default:
		return 0, errors.New("invalid whence")
	}
}

func (f *partialFile) Truncate(size int64) error {
	if size < 0 || size > int64(len(f.data)) {
		return errors.New("invalid truncate")
	}
	f.data = f.data[:size]
	return nil
}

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

func TestDailyWriterWriteAfterCloseDoesNotReopen(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	if _, err := w.Write([]byte("{\"event\":\"before-close\"}\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := w.Write([]byte("{\"event\":\"after-close\"}\n")); err == nil {
		t.Fatal("write after close should fail")
	}
	if w.file != nil {
		t.Fatal("close must not leave a reopened file handle")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "2027-01-01.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{\"event\":\"before-close\"}\n" {
		t.Fatalf("closed writer appended data: %q", raw)
	}
}

func TestDailyWriterRollsBackPartialWrite(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.Write([]byte("{\"event\":\"ok\"}\n")); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	if err := w.file.Close(); err != nil {
		t.Fatalf("close seed file: %v", err)
	}

	w.file = &partialFile{data: []byte("{\"event\":\"ok\"}\n"), failAfter: 4}
	if _, err := w.Write([]byte("{\"event\":\"broken\"}\n")); err == nil {
		t.Fatal("expected partial write error")
	}
	got := w.file.(*partialFile).data
	if string(got) != "{\"event\":\"ok\"}\n" {
		t.Fatalf("partial line was not rolled back: %q", got)
	}
}

func TestDailyWriterOpensWithoutAppendFlag(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	w, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("openDaily: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.Write([]byte("{\"event\":\"first\"}\n")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	f, ok := w.file.(*os.File)
	if !ok {
		t.Fatalf("expected *os.File, got %T", w.file)
	}
	if err := f.Truncate(0); err != nil {
		t.Fatalf("Truncate should work on the daily handle: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	w2, err := openDaily(dailyOptions{
		dir:        dir,
		retainDays: 30,
		now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = w2.Close() })
	if _, err := w2.Write([]byte("{\"event\":\"second\"}\n")); err != nil {
		t.Fatalf("second write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "2027-01-01.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{\"event\":\"second\"}\n" {
		t.Fatalf("reopen should keep existing prefix only if truncate persisted, got %q", raw)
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
