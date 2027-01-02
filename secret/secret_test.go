package secret_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/SongZihuan/hbot/secret"
)

func randomKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, k); err != nil {
		t.Fatal(err)
	}
	return k
}

type captureRT struct {
	gotHeader string
}

func (c *captureRT) RoundTrip(req *http.Request) (*http.Response, error) {
	c.gotHeader = req.Header.Get("Authorization")
	if req.Header.Get("X-Api-Key") != "" {
		c.gotHeader = "X-Api-Key:" + req.Header.Get("X-Api-Key")
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestConfigValidate(t *testing.T) {
	if err := (secret.Config{}).Validate(); !errors.Is(err, secret.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for empty config, got %v", err)
	}
	if err := (secret.Config{DBPath: "x.db", MasterKey: []byte("short"), PrivateKey: randomKey(t)}).Validate(); !errors.Is(err, secret.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for short master key, got %v", err)
	}
	if err := (secret.Config{DBPath: "x.db", MasterKey: randomKey(t), PrivateKey: []byte("short")}).Validate(); !errors.Is(err, secret.ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for short private key, got %v", err)
	}
}

func TestStoreEncryptReloadSealAndInject(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "data", "secret.db")
	master := randomKey(t)
	priv := randomKey(t)

	s1, err := secret.NewService(secret.Config{DBPath: dbPath, MasterKey: master, PrivateKey: priv})
	if err != nil {
		t.Fatalf("NewService s1: %v", err)
	}
	defer func() { _ = s1.Close() }()

	if err := s1.Set("bot1", "llm", "sk-super-secret-value"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected db perm 0600, got %o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db: %v", err)
	}
	if bytes.Contains(raw, []byte("sk-super-secret-value")) {
		t.Fatal("secret.db must not contain plaintext secret")
	}

	// Open second handle to simulate cross-process access.
	s2, err := secret.NewService(secret.Config{DBPath: dbPath, MasterKey: master, PrivateKey: priv})
	if err != nil {
		t.Fatalf("NewService s2: %v", err)
	}
	defer func() { _ = s2.Close() }()

	names := s2.ListNames("bot1")
	if len(names) != 1 || names[0] != "llm" {
		t.Fatalf("unexpected names: %v", names)
	}

	// Sealed envelope write via s2 must be immediately visible in s1 via reload.
	sealed, err := secret.Seal(s2.PublicKey(), "tg-token-999")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := s2.SetSealed("bot1", "telegram", sealed); err != nil {
		t.Fatalf("SetSealed: %v", err)
	}
	if !s1.Has("bot1", "telegram") {
		t.Fatal("expected s1 to see secret written by s2")
	}
	got, err := s1.Get("bot1", "telegram")
	if err != nil || got != "tg-token-999" {
		t.Fatalf("expected tg-token-999, got %q err=%v", got, err)
	}

	// Tampered sealed payload must be rejected.
	bad := append([]byte(nil), sealed...)
	bad[len(bad)-1] ^= 0xff
	if err := s2.SetSealed("bot1", "telegram", bad); err == nil {
		t.Fatal("expected tampered sealed payload to fail")
	}

	// Injectors.
	inj, err := s1.BearerInjector("bot1", "llm")
	if err != nil {
		t.Fatalf("BearerInjector: %v", err)
	}
	capRT := &captureRT{}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if _, err := inj.RoundTripper(capRT).RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if capRT.gotHeader != "Bearer sk-super-secret-value" {
		t.Fatalf("unexpected Authorization header: %q", capRT.gotHeader)
	}

	hInj, err := s1.HeaderInjector("bot1", "telegram", "X-Api-Key")
	if err != nil {
		t.Fatalf("HeaderInjector: %v", err)
	}
	if _, err := hInj.RoundTripper(capRT).RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip X-Api-Key: %v", err)
	}
	if capRT.gotHeader != "X-Api-Key:tg-token-999" {
		t.Fatalf("unexpected X-Api-Key header: %q", capRT.gotHeader)
	}

	// Delete.
	if err := s2.Delete("bot1", "telegram"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if s1.Has("bot1", "telegram") {
		t.Fatal("expected telegram secret to be deleted")
	}
}
