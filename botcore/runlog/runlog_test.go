package runlog_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore/runlog"
)

func TestLoggerWritesRedactedJSONLAndDoesNotTouchStateDB(t *testing.T) {
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name         string
		secret       string
		escaped      string
		checkStateDB bool
		checkFields  bool
		attrs        func(secret string) []slog.Attr
	}{
		{
			name:         "string_secret_and_state_db_untouched",
			secret:       "live-secret-value",
			checkStateDB: true,
			checkFields:  true,
			attrs: func(secret string) []slog.Attr {
				return []slog.Attr{
					slog.String(runlog.FieldRoundID, "r1"),
					slog.String(runlog.FieldToolCallID, "c1"),
					slog.String(runlog.FieldToolName, "echo"),
					slog.String(runlog.FieldArguments, `{"token":"`+secret+`"}`),
				}
			},
		},
		{
			name:    "structured_and_escaped_secret",
			secret:  "tok\"en-value",
			escaped: `tok\"en-value`,
			attrs: func(secret string) []slog.Attr {
				return []slog.Attr{
					slog.Any(runlog.FieldArguments, map[string]string{"token": secret}),
					slog.String(runlog.FieldContent, `{"token":"tok\"en-value"}`),
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			statePath := filepath.Join(dataDir, "state.db")
			if tc.checkStateDB {
				if err := os.WriteFile(statePath, []byte("sqlite-bytes"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			lg, err := runlog.Open(runlog.Options{
				BotID:      "bot-a",
				DataDir:    dataDir,
				RetainDays: 30,
				Secrets:    []string{tc.secret},
				Now:        func() time.Time { return now },
			})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = lg.Close() })

			lg.Emit(runlog.EventToolCall, tc.attrs(tc.secret)...)
			if err := lg.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			raw, err := os.ReadFile(filepath.Join(dataDir, runlog.DirName, "2027-01-01.jsonl"))
			if err != nil {
				t.Fatalf("read event file: %v", err)
			}
			if strings.Contains(string(raw), tc.secret) || (tc.escaped != "" && strings.Contains(string(raw), tc.escaped)) {
				t.Fatalf("secret leaked into run log: %s", raw)
			}
			var rec map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
				t.Fatalf("json: %v body=%s", err, raw)
			}
			if tc.checkFields {
				if rec[runlog.FieldEvent] != runlog.EventToolCall || rec[runlog.FieldBotID] != "bot-a" || rec[runlog.FieldRoundID] != "r1" {
					t.Fatalf("unexpected record: %#v", rec)
				}
				if rec[runlog.FieldTime] == nil {
					t.Fatal("missing time field")
				}
			}
			if tc.checkStateDB {
				gotState, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				if string(gotState) != "sqlite-bytes" {
					t.Fatalf("state.db was modified: %q", gotState)
				}
			}
		})
	}
}

func TestLoggerRedactsDynamicSecretsFunc(t *testing.T) {
	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	current := "initial-secret-123"
	lg, err := runlog.Open(runlog.Options{
		BotID:       "bot-dyn",
		DataDir:     dataDir,
		RetainDays:  30,
		SecretsFunc: func() []string { return []string{current} },
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })

	// 模拟运行中轮换密钥后继续写运行日志。
	current = "rotated-secret-456"
	lg.Emit(runlog.EventToolCall, slog.String(runlog.FieldArguments, `{"k":"rotated-secret-456"}`))
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, runlog.DirName, "2027-01-01.jsonl"))
	if err != nil {
		t.Fatalf("read event file: %v", err)
	}
	if strings.Contains(string(raw), "rotated-secret-456") {
		t.Fatalf("rotated secret leaked into run log: %s", raw)
	}
}
