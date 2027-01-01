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
	cases := []struct {
		name         string
		retainDays   int
		now          time.Time
		rotateTo     time.Time
		expiredFiles []string
		keepFiles    []string
		dropOnRotate []string
	}{
		{
			name:         "retain_30_days_cleans_on_open_and_rotate",
			retainDays:   30,
			now:          time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC),
			rotateTo:     time.Date(2027, 2, 2, 0, 0, 1, 0, time.UTC),
			expiredFiles: []string{"2026-12-31.jsonl"},
			keepFiles:    []string{"2027-01-02.jsonl", "notes.txt"},
			dropOnRotate: []string{"2027-01-02.jsonl"},
		},
		{
			name:       "retain_negative_keeps_forever",
			retainDays: -1,
			now:        time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			keepFiles:  []string{"2020-01-01.jsonl"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range append(append([]string(nil), tc.expiredFiles...), tc.keepFiles...) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("data\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			now := tc.now
			w, err := openDaily(dailyOptions{
				dir:        dir,
				retainDays: tc.retainDays,
				now:        func() time.Time { return now },
			})
			if err != nil {
				t.Fatalf("openDaily: %v", err)
			}
			t.Cleanup(func() { _ = w.Close() })

			for _, name := range tc.expiredFiles {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("expired file %s should be removed on open, stat err=%v", name, err)
				}
			}
			for _, name := range tc.keepFiles {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					t.Fatalf("file %s should stay on open: %v", name, err)
				}
			}
			if tc.rotateTo.IsZero() {
				return
			}
			now = tc.rotateTo
			if _, err := w.Write([]byte("{\"event\":\"rotate\"}\n")); err != nil {
				t.Fatalf("write after retain window: %v", err)
			}
			for _, name := range tc.dropOnRotate {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("file %s that expired after rotate should be removed, stat err=%v", name, err)
				}
			}
		})
	}
}
