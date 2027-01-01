package eventlog_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/SongZihuan/hbot/botcore/eventlog"
)

func TestRedactReplacesKnownSecretsAndCommonFormats(t *testing.T) {
	secret := "super-secret-token-value"
	escapedSecret := "tok\"en\\value"
	escaped := `tok\"en\\value`
	b64Secret := "live-secret-value"
	b64Encoded := base64.StdEncoding.EncodeToString([]byte(b64Secret))

	cases := []struct {
		name           string
		input          string
		secrets        []string
		wantExact      string
		wantContains   []string
		wantNotContain []string
		checkValidJSON bool
	}{
		{
			name:    "known_and_common_formats",
			input:   "auth=" + secret + " short=ab openai=sk-abcdefghijklmnopqrstuvwxyz1234 bearer=Bearer abc.def.ghi telegram=123456789:AAHxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			secrets: []string{secret, "ab"},
			wantNotContain: []string{
				secret,
				"sk-abcdefghijklmnopqrstuvwxyz1234",
				"Bearer abc.def.ghi",
				"123456789:AAHxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			},
			wantContains: []string{eventlog.Redacted, "ab"},
		},
		{
			name:           "json_escaped_secret",
			input:          `{"token":"` + escaped + `"}`,
			secrets:        []string{escapedSecret},
			wantNotContain: []string{escapedSecret, escaped},
			wantContains:   []string{eventlog.Redacted},
			checkValidJSON: true,
		},
		{
			name:           "base64_secret",
			input:          `{"blob":"` + b64Encoded + `"}`,
			secrets:        []string{b64Secret},
			wantNotContain: []string{b64Secret, b64Encoded},
			checkValidJSON: true,
		},
		{
			name:      "longer_secret_first",
			input:     "token=secret12XXXX",
			secrets:   []string{"secret12", "secret12XXXX"},
			wantExact: "token=" + eventlog.Redacted,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := eventlog.Redact(tc.input, tc.secrets)
			if tc.wantExact != "" && got != tc.wantExact {
				t.Fatalf("got %q, want %q", got, tc.wantExact)
			}
			for _, bad := range tc.wantNotContain {
				if strings.Contains(got, bad) {
					t.Fatalf("secret %q leaked in %q", bad, got)
				}
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(got, want) {
					t.Fatalf("expected %q in %q", want, got)
				}
			}
			if tc.checkValidJSON && !json.Valid([]byte(got)) {
				t.Fatalf("redacted JSON became invalid: %q", got)
			}
		})
	}
}

func TestTruncateCapsAt64KiBOnUTF8Boundary(t *testing.T) {
	short, n, cut := eventlog.Truncate("hello")
	if cut || n != 5 || short != "hello" {
		t.Fatalf("short truncate: got %q n=%d cut=%v", short, n, cut)
	}

	prefix := strings.Repeat("a", eventlog.MaxPayloadBytes-1)
	raw := prefix + "世界"
	got, orig, truncated := eventlog.Truncate(raw)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if orig != len(raw) {
		t.Fatalf("orig len=%d want %d", orig, len(raw))
	}
	if len(got) > eventlog.MaxPayloadBytes {
		t.Fatalf("truncated len=%d exceeds %d", len(got), eventlog.MaxPayloadBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated payload is not valid UTF-8")
	}
	if strings.Contains(got, "世") || strings.Contains(got, "界") {
		t.Fatalf("partial rune should be dropped, got suffix %q", got[len(got)-8:])
	}
}
