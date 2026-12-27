package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/SongZihuan/hbot/contract"
)

const (
	keyFileName  = "vault.key"
	dataFileName = "vault.enc"
)

// Vault stores per-(botID, scope) credentials encrypted with AES-256-GCM at rest.
// Plaintext values are only ever injected at the HTTP transport boundary or
// handed to embedded module configs during assembly.
type Vault struct {
	mu      sync.Mutex
	keyPath string
	encPath string
	key     []byte
	entries map[string]string
}

func entryKey(botID, scope string) string {
	return botID + "\x00" + scope
}

// Open opens or initializes a Vault inside homeDir (0700).
func Open(homeDir string) (*Vault, error) {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("vault: create home dir: %w", err)
	}
	keyPath := filepath.Join(homeDir, keyFileName)
	encPath := filepath.Join(homeDir, dataFileName)

	key, err := loadOrCreateKey(keyPath)
	if err != nil {
		return nil, err
	}
	v := &Vault{
		keyPath: keyPath,
		encPath: encPath,
		key:     key,
		entries: make(map[string]string),
	}
	if err := v.load(); err != nil {
		return nil, err
	}
	return v, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) != 32 {
			return nil, fmt.Errorf("vault: invalid key length %d", len(data))
		}
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("vault: read key: %w", err)
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("vault: generate key: %w", err)
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, fmt.Errorf("vault: write key: %w", err)
	}
	return key, nil
}

func (v *Vault) load() error {
	raw, err := os.ReadFile(v.encPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vault: read data: %w", err)
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return fmt.Errorf("vault: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("vault: gcm: %w", err)
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return errors.New("vault: corrupted encrypted vault")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return fmt.Errorf("vault: decrypt: %w", err)
	}
	if err := json.Unmarshal(plain, &v.entries); err != nil {
		return fmt.Errorf("vault: decode entries: %w", err)
	}
	return nil
}

func (v *Vault) saveLocked() error {
	plain, err := json.Marshal(v.entries)
	if err != nil {
		return fmt.Errorf("vault: encode entries: %w", err)
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return fmt.Errorf("vault: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("vault: gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("vault: nonce: %w", err)
	}
	ciphertext := gcm.Seal(nonce, nonce, plain, nil)
	tmp := v.encPath + ".tmp"
	if err := os.WriteFile(tmp, ciphertext, 0o600); err != nil {
		return fmt.Errorf("vault: write temp: %w", err)
	}
	if err := os.Rename(tmp, v.encPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("vault: commit: %w", err)
	}
	return nil
}

// Set stores a credential for (botID, scope).
func (v *Vault) Set(botID, scope, secret string) error {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(scope) == "" {
		return errors.New("vault: botID and scope are required")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.entries[entryKey(botID, scope)] = secret
	return v.saveLocked()
}

// Get retrieves a credential for (botID, scope).
func (v *Vault) Get(botID, scope string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	val, ok := v.entries[entryKey(botID, scope)]
	if !ok {
		return "", fmt.Errorf("%w: %s/%s", contract.ErrNotFound, botID, scope)
	}
	return val, nil
}

// Delete removes a credential for (botID, scope).
func (v *Vault) Delete(botID, scope string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.entries, entryKey(botID, scope))
	return v.saveLocked()
}

// List returns stored scope names for botID (never secret values).
func (v *Vault) List(botID string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	prefix := botID + "\x00"
	var out []string
	for k := range v.entries {
		if strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	sort.Strings(out)
	return out
}

type headerInjector struct {
	header string
	value  string
}

func (i headerInjector) RoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		cloned.Header.Set(i.header, i.value)
		return base.RoundTrip(cloned)
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// BearerInjector returns an opaque HTTPAuthInjector setting Authorization: Bearer <secret>.
func (v *Vault) BearerInjector(botID, scope string) (contract.HTTPAuthInjector, error) {
	secret, err := v.Get(botID, scope)
	if err != nil {
		return nil, err
	}
	return headerInjector{header: "Authorization", value: "Bearer " + secret}, nil
}

// HeaderInjector returns an opaque HTTPAuthInjector setting headerName: <secret>.
func (v *Vault) HeaderInjector(botID, scope, headerName string) (contract.HTTPAuthInjector, error) {
	if strings.TrimSpace(headerName) == "" {
		return v.BearerInjector(botID, scope)
	}
	secret, err := v.Get(botID, scope)
	if err != nil {
		return nil, err
	}
	return headerInjector{header: headerName, value: secret}, nil
}
