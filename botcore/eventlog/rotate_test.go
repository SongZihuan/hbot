package eventlog_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/eventlog"
)

func TestDailyWriterRotatesAcrossMidnight(t *testing.T) {
	dataDir := t.TempDir()
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 31, 23, 59, 0, 0, loc)
	lg, err := eventlog.Open(eventlog.Options{
		BotID:      "bot-a",
		DataDir:    dataDir,
		RetainDays: 30,
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })

	lg.Emit("before")
	now = time.Date(2027, 1, 1, 0, 0, 1, 0, loc)
	lg.Emit("after")
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	eventsDir := filepath.Join(dataDir, eventlog.DirName)
	for _, tc := range []struct {
		file  string
		event string
	}{
		{file: "2026-12-31.jsonl", event: "before"},
		{file: "2027-01-01.jsonl", event: "after"},
	} {
		raw, err := os.ReadFile(filepath.Join(eventsDir, tc.file))
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		var rec map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
			t.Fatalf("decode %s: %v body=%s", tc.file, err, raw)
		}
		if rec[eventlog.FieldEvent] != tc.event {
			t.Fatalf("%s event = %v, want %q", tc.file, rec[eventlog.FieldEvent], tc.event)
		}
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
			dataDir := t.TempDir()
			eventsDir := filepath.Join(dataDir, eventlog.DirName)
			if err := os.MkdirAll(eventsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range append(append([]string(nil), tc.expiredFiles...), tc.keepFiles...) {
				if err := os.WriteFile(filepath.Join(eventsDir, name), []byte("data\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			now := tc.now
			lg, err := eventlog.Open(eventlog.Options{
				BotID:      "bot-a",
				DataDir:    dataDir,
				RetainDays: tc.retainDays,
				Now:        func() time.Time { return now },
			})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = lg.Close() })

			for _, name := range tc.expiredFiles {
				if _, err := os.Stat(filepath.Join(eventsDir, name)); !os.IsNotExist(err) {
					t.Fatalf("expired file %s should be removed on open, stat err=%v", name, err)
				}
			}
			for _, name := range tc.keepFiles {
				if _, err := os.Stat(filepath.Join(eventsDir, name)); err != nil {
					t.Fatalf("file %s should stay on open: %v", name, err)
				}
			}
			if tc.rotateTo.IsZero() {
				return
			}
			now = tc.rotateTo
			lg.Emit("rotate")
			if err := lg.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			for _, name := range tc.dropOnRotate {
				if _, err := os.Stat(filepath.Join(eventsDir, name)); !os.IsNotExist(err) {
					t.Fatalf("file %s that expired after rotate should be removed, stat err=%v", name, err)
				}
			}
		})
	}
}
