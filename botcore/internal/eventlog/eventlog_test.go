package eventlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoggerWritesRedactedJSONLAndDoesNotTouchStateDB(t *testing.T) {
	dataDir := t.TempDir()
	statePath := filepath.Join(dataDir, "state.db")
	if err := os.WriteFile(statePath, []byte("sqlite-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	lg, err := Open(Options{
		BotID:      "bot-a",
		DataDir:    dataDir,
		RetainDays: 30,
		Secrets:    []string{"live-secret-value"},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })

	lg.Emit(EventToolCall,
		slog.String(FieldRoundID, "r1"),
		slog.String(FieldToolCallID, "c1"),
		slog.String(FieldToolName, "echo"),
		slog.String(FieldArguments, `{"token":"live-secret-value"}`),
	)
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dataDir, DirName, "2027-01-01.jsonl"))
	if err != nil {
		t.Fatalf("read event file: %v", err)
	}
	if strings.Contains(string(raw), "live-secret-value") {
		t.Fatalf("secret leaked into event log: %s", raw)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
		t.Fatalf("json: %v body=%s", err, raw)
	}
	if rec[FieldEvent] != EventToolCall || rec[FieldBotID] != "bot-a" || rec[FieldRoundID] != "r1" {
		t.Fatalf("unexpected record: %#v", rec)
	}
	if rec[FieldTime] == nil {
		t.Fatal("missing time field")
	}

	gotState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotState) != "sqlite-bytes" {
		t.Fatalf("state.db was modified: %q", gotState)
	}
}

func TestLoggerWriteFailureDoesNotPanic(t *testing.T) {
	var warn bytes.Buffer
	lg := &Logger{
		botID:  "bot-a",
		warn:   slog.New(slog.NewTextHandler(&warn, nil)),
		writer: failWriter{},
		now:    time.Now,
	}
	lg.handler = newJSONHandler(handlerOptions{botID: "bot-a", writer: lg, secrets: nil})

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("Emit panicked: %v", rec)
		}
	}()
	lg.Emit(EventToolStart, slog.String(FieldToolCallID, "c1"))
	lg.Emit(EventToolEnd, slog.String(FieldToolCallID, "c1"))
	if warn.Len() == 0 {
		t.Fatal("expected a warning on write failure")
	}
	first := warn.String()
	lg.Emit(EventToolStart, slog.String(FieldToolCallID, "c2"))
	if strings.Count(warn.String(), "event log") < 1 {
		t.Fatalf("warning text missing: %q", warn.String())
	}
	if warn.Len() != len(first) && strings.Count(warn.String(), "write failed") > 1 {
		t.Fatalf("write failure warning should be rate-limited, got %q", warn.String())
	}
}

func TestLoggerConcurrentEmit(t *testing.T) {
	dataDir := t.TempDir()
	lg, err := Open(Options{BotID: "bot-a", DataDir: dataDir, RetainDays: 7})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lg.Emit(EventJobStatus, slog.String(FieldJobID, "j1"), slog.String(FieldStatus, "running"))
		}()
	}
	wg.Wait()
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(dataDir, DirName))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one daily file, got %d", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, DirName, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 20 {
		t.Fatalf("got %d lines, want 20", len(lines))
	}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("invalid json line %q: %v", line, err)
		}
	}
}

func TestOpenCreatesEventsDirOnly(t *testing.T) {
	dataDir := t.TempDir()
	lg, err := Open(Options{BotID: "bot-a", DataDir: dataDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = lg.Close() })
	info, err := os.Stat(filepath.Join(dataDir, DirName))
	if err != nil || !info.IsDir() {
		t.Fatalf("events dir missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state.db")); !os.IsNotExist(err) {
		t.Fatal("Open must not create state.db")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestLoggerRedactsStructuredAndEscapedSecrets(t *testing.T) {
	dataDir := t.TempDir()
	secret := "tok\"en-value"
	lg, err := Open(Options{
		BotID:   "bot-a",
		DataDir: dataDir,
		Secrets: []string{secret},
		Now:     func() time.Time { return time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	lg.Emit(EventToolCall,
		slog.Any(FieldArguments, map[string]string{"token": secret}),
		slog.String(FieldContent, `{"token":"tok\"en-value"}`),
	)
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, DirName, "2027-01-01.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), `tok\"en-value`) {
		t.Fatalf("secret leaked: %s", raw)
	}
}

func TestLoggerEmitAfterCloseDoesNotPanic(t *testing.T) {
	dataDir := t.TempDir()
	lg, err := Open(Options{BotID: "bot-a", DataDir: dataDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := lg.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lg.Emit(EventToolStart, slog.String(FieldToolCallID, "c1"))
}

func TestJSONHandlerPreservesEncodingJSONShapes(t *testing.T) {
	var buf bytes.Buffer
	secret := "live-secret-value"
	h := newJSONHandler(handlerOptions{botID: "bot-a", writer: &buf, secrets: []string{secret}})

	type node struct {
		V string `json:"v"`
	}
	shared := &node{V: "keep-me"}
	rec := slog.NewRecord(time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), slog.LevelInfo, EventToolCall, 0)
	rec.AddAttrs(
		slog.Any(FieldArguments, json.RawMessage(`{"n":9007199254740993,"token":"`+secret+`"}`)),
		slog.Any("pair", []*node{shared, shared}),
		slog.Any("blob", []byte(secret)),
		slog.Int64("message_id", 9007199254740993),
	)
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	line := bytes.TrimSpace(buf.Bytes())
	if !json.Valid(line) {
		t.Fatalf("line is not valid JSON: %s", line)
	}
	if strings.Contains(string(line), secret) {
		t.Fatalf("secret leaked: %s", line)
	}
	if !strings.Contains(string(line), "9007199254740993") {
		t.Fatalf("large integer was rounded: %s", line)
	}

	var got map[string]any
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatal(err)
	}
	args, ok := got[FieldArguments].(map[string]any)
	if !ok {
		t.Fatalf("raw JSON arguments became %T: %#v", got[FieldArguments], got[FieldArguments])
	}
	if args["token"] != Redacted {
		t.Fatalf("arguments token = %#v", args["token"])
	}
	pair, ok := got["pair"].([]any)
	if !ok || len(pair) != 2 || pair[0] == nil || pair[1] == nil {
		t.Fatalf("shared pointers were dropped: %#v", got["pair"])
	}
}

func TestJSONHandlerTruncatesToolResult(t *testing.T) {
	var buf bytes.Buffer
	h := newJSONHandler(handlerOptions{botID: "bot-a", writer: &buf})
	rec := slog.NewRecord(time.Now(), slog.LevelInfo, EventToolResult, 0)
	long := strings.Repeat("a", MaxPayloadBytes+8)
	rec.AddAttrs(slog.String(FieldResult, long))
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &got); err != nil {
		t.Fatal(err)
	}
	result, _ := got[FieldResult].(string)
	if len(result) > MaxPayloadBytes {
		t.Fatalf("result len=%d", len(result))
	}
	if got[FieldTruncated] != true {
		t.Fatalf("truncated flag missing: %#v", got)
	}
	if got[FieldResultBytes] != float64(len(long)) {
		t.Fatalf("result_bytes=%#v want %d", got[FieldResultBytes], len(long))
	}
}

func TestJSONHandlerHandleUsesRecordTime(t *testing.T) {
	var buf bytes.Buffer
	h := newJSONHandler(handlerOptions{botID: "bot-a", writer: &buf})
	rec := slog.NewRecord(time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), slog.LevelInfo, EventModelThink, 0)
	rec.AddAttrs(slog.String(FieldContent, "hello"), slog.String(FieldReasoning, "step"))
	if err := h.Handle(context.Background(), rec); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &got); err != nil {
		t.Fatal(err)
	}
	if got[FieldEvent] != EventModelThink || got[FieldContent] != "hello" || got[FieldReasoning] != "step" {
		t.Fatalf("unexpected json: %#v", got)
	}
}
