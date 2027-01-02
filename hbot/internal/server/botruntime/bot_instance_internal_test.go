package botruntime

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRecoverBotServe(t *testing.T) {
	if err := recoverBotServe("alpha", func() error { return nil }); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
	wantErr := errors.New("boom")
	if err := recoverBotServe("alpha", func() error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	err := recoverBotServe("alpha", func() error { panic(strings.Repeat("错", 300)) })
	if err == nil {
		t.Fatal("expected error from panic")
	}
	msg := err.Error()
	if !strings.Contains(msg, "alpha") || !strings.Contains(msg, "goroutine ") || !strings.Contains(msg, "...(truncated)") || !utf8.ValidString(msg) {
		t.Fatalf("unexpected panic error: %q", msg)
	}
}
