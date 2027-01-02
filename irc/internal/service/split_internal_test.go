package service

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitMessageBreaksLinesAndLongText(t *testing.T) {
	parts := splitMessage("hello\nworld")
	if len(parts) != 2 || parts[0] != "hello" || parts[1] != "world" {
		t.Fatalf("unexpected split: %#v", parts)
	}

	long := strings.Repeat("测", 200)
	chunks := splitMessage(long)
	if len(chunks) < 2 {
		t.Fatalf("expected long line to split, got %d", len(chunks))
	}
	var joined strings.Builder
	for _, chunk := range chunks {
		if len(chunk) > maxPrivmsgBytes {
			t.Fatalf("chunk exceeds limit: %d", len(chunk))
		}
		if !utf8.ValidString(chunk) {
			t.Fatalf("chunk is not valid utf8: %q", chunk)
		}
		joined.WriteString(chunk)
	}
	if joined.String() != long {
		t.Fatal("split lost content")
	}
}
