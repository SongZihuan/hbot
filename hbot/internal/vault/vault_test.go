package vault

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

type captureRT struct {
	gotHeader string
}

func (c *captureRT) RoundTrip(req *http.Request) (*http.Response, error) {
	c.gotHeader = req.Header.Get("Authorization")
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestVaultEncryptAndInject(t *testing.T) {
	dir := t.TempDir()
	v, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := v.Set("bot1", "llm", "sk-super-secret-value"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// File permissions must be 0600 and ciphertext must not contain plaintext.
	for _, name := range []string{keyFileName, dataFileName} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected %s perm 0600, got %o", name, info.Mode().Perm())
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, dataFileName))
	if err != nil {
		t.Fatalf("read enc: %v", err)
	}
	if bytes.Contains(raw, []byte("sk-super-secret-value")) {
		t.Fatal("vault.enc must not contain plaintext secret")
	}

	// Reopen and verify round-trip + list + injector.
	v2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	scopes := v2.List("bot1")
	if len(scopes) != 1 || scopes[0] != "llm" {
		t.Fatalf("unexpected scopes: %v", scopes)
	}
	inj, err := v2.BearerInjector("bot1", "llm")
	if err != nil {
		t.Fatalf("BearerInjector: %v", err)
	}
	capRT := &captureRT{}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if _, err := inj.RoundTripper(capRT).RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if capRT.gotHeader != "Bearer sk-super-secret-value" {
		t.Fatalf("unexpected injected header: %q", capRT.gotHeader)
	}
}
