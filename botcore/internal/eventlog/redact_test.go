package eventlog

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactReplacesKnownSecretsAndCommonFormats(t *testing.T) {
	secret := "super-secret-token-value"
	in := "auth=" + secret + " short=ab openai=sk-abcdefghijklmnopqrstuvwxyz1234 bearer=Bearer abc.def.ghi telegram=123456789:AAHxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	got := Redact(in, []string{secret, "ab"})
	if strings.Contains(got, secret) {
		t.Fatalf("known secret leaked: %q", got)
	}
	if strings.Contains(got, "sk-abcdefghijklmnopqrstuvwxyz1234") {
		t.Fatalf("openai-like key leaked: %q", got)
	}
	if strings.Contains(got, "Bearer abc.def.ghi") {
		t.Fatalf("bearer token leaked: %q", got)
	}
	if strings.Contains(got, "123456789:AAHxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx") {
		t.Fatalf("telegram-like token leaked: %q", got)
	}
	if !strings.Contains(got, Redacted) {
		t.Fatalf("expected placeholder %q in %q", Redacted, got)
	}
	if !strings.Contains(got, "ab") {
		t.Fatalf("short secret %q should be ignored, got %q", "ab", got)
	}
}

func TestRedactReplacesJSONEscapedSecret(t *testing.T) {
	secret := "tok\"en\\value"
	escaped := `tok\"en\\value`
	got := Redact(`{"token":"`+escaped+`"}`, []string{secret})
	if strings.Contains(got, secret) || strings.Contains(got, escaped) {
		t.Fatalf("escaped secret leaked: %q", got)
	}
	if !strings.Contains(got, Redacted) {
		t.Fatalf("expected placeholder in %q", got)
	}
}

func TestRedactValueWalksStructuredPayloads(t *testing.T) {
	secret := "live-secret-value"
	got := redactValue(map[string]string{"token": secret}, []string{secret})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("map secret leaked: %s", raw)
	}

	got = redactValue([]string{"prefix-" + secret}, []string{secret})
	raw, err = json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("slice secret leaked: %s", raw)
	}
}

func TestRedactValueKeepsNestedBytesAsText(t *testing.T) {
	secret := "live-secret-value"
	got := redactValue(map[string]any{"blob": []byte(secret)}, []string{secret})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("nested []byte secret leaked: %s", raw)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	if strings.Contains(string(raw), encoded) {
		t.Fatalf("nested []byte was logged as base64: %s", raw)
	}
	if !strings.Contains(string(raw), Redacted) {
		t.Fatalf("expected placeholder in %s", raw)
	}
}

func TestRedactValuePreservesLargeIntegers(t *testing.T) {
	const id int64 = 9007199254740993 // 2^53+1，float64 无法精确表示
	got := redactValue(map[string]any{"message_id": id, "nested": []any{id}}, nil)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "9007199254740993") {
		t.Fatalf("large integer was rounded: %s", raw)
	}
}

func TestRedactPrefersLongerSecretFirst(t *testing.T) {
	got := Redact("token=secret12XXXX", []string{"secret12", "secret12XXXX"})
	if got != "token="+Redacted {
		t.Fatalf("longer secret should be replaced as a whole, got %q", got)
	}
}

func TestTruncateCapsAt64KiBOnUTF8Boundary(t *testing.T) {
	short, n, cut := Truncate("hello")
	if cut || n != 5 || short != "hello" {
		t.Fatalf("short truncate: got %q n=%d cut=%v", short, n, cut)
	}

	prefix := strings.Repeat("a", MaxPayloadBytes-1)
	raw := prefix + "世界"
	got, orig, truncated := Truncate(raw)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if orig != len(raw) {
		t.Fatalf("orig len=%d want %d", orig, len(raw))
	}
	if len(got) > MaxPayloadBytes {
		t.Fatalf("truncated len=%d exceeds %d", len(got), MaxPayloadBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated payload is not valid UTF-8")
	}
	if strings.Contains(got, "世") || strings.Contains(got, "界") {
		t.Fatalf("partial rune should be dropped, got suffix %q", got[len(got)-8:])
	}
}
