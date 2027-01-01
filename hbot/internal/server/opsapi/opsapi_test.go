package opsapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/hbot/internal/server/opsapi"
	"github.com/SongZihuan/hbot/secret"
)

const (
	testTokenPrefix      = "hbot_ops_"
	testMaxJSONBodyBytes = 256 << 10
)

type fakeBackend struct {
	bots    []commonopsapi.BotInfo
	bundle  []byte
	checkFn func(id string, raw []byte) error
}

func (f *fakeBackend) ListBots() []commonopsapi.BotInfo { return f.bots }
func (f *fakeBackend) StartBot(string) error            { return nil }
func (f *fakeBackend) StopBot(string) error             { return nil }
func (f *fakeBackend) RestartBot(string) error          { return nil }
func (f *fakeBackend) GetBot(string) (config.BotConfig, error) {
	return config.BotConfig{}, nil
}
func (f *fakeBackend) CheckBot(id string, raw []byte) error {
	if f.checkFn != nil {
		return f.checkFn(id, raw)
	}
	return nil
}
func (f *fakeBackend) PushBot(string, []byte) error { return nil }
func (f *fakeBackend) DeleteBot(string) error       { return nil }
func (f *fakeBackend) ExportBotBundle(_ string, w io.Writer) error {
	_, err := w.Write(f.bundle)
	return err
}
func (f *fakeBackend) ImportBotBundle(_ string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.bundle = data
	return nil
}

func TestOpsAPIPairSealedSecretBundleAndRevoke(t *testing.T) {
	dir := t.TempDir()
	mk := make([]byte, 32)
	pk := make([]byte, 32)
	_, _ = rand.Read(mk)
	_, _ = rand.Read(pk)

	secStore, err := secret.NewService(secret.Config{
		DBPath:     filepath.Join(dir, "secret.db"),
		MasterKey:  mk,
		PrivateKey: pk,
	})
	if err != nil {
		t.Fatalf("open secret store: %v", err)
	}
	defer func() { _ = secStore.Close() }()

	tokStore, err := opsapi.OpenTokenStore(filepath.Join(dir, "ops_tokens.json"))
	if err != nil {
		t.Fatalf("open token store: %v", err)
	}
	pair := opsapi.NewPairManager(tokStore)
	backend := &fakeBackend{
		bots:   []commonopsapi.BotInfo{{ID: "b1", Provider: "openai", Model: "gpt-4o-mini", State: "running"}},
		bundle: []byte("gz-bytes"),
	}

	srv := httptest.NewServer(opsapi.NewHandler(opsapi.Options{
		Bots:    backend,
		Bundles: backend,
		Secrets: secStore,
		Tokens:  tokStore,
		Pair:    pair,
		Version: "test",
		ReadLogs: func(_ context.Context, _ int, w io.Writer) error {
			_, err := w.Write([]byte("line1\n"))
			return err
		},
	}))
	defer srv.Close()

	// Unauthenticated status must fail with 401.
	resp, err := http.Get(srv.URL + "/v1/ops/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	// Issue one-time pairing code and redeem.
	issuedPair, err := pair.Issue(commonopsapi.PairIssueRequest{Label: "laptop"})
	if err != nil {
		t.Fatalf("pair.Issue: %v", err)
	}
	body, _ := json.Marshal(commonopsapi.PairRedeemRequest{Code: issuedPair.Code})
	resp, err = http.Post(srv.URL+"/v1/ops/pair/exchange", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var redeemed commonopsapi.PairRedeemResponse
	_ = json.NewDecoder(resp.Body).Decode(&redeemed)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(redeemed.Token, testTokenPrefix) {
		t.Fatalf("unexpected pair redeem: status=%d resp=%+v", resp.StatusCode, redeemed)
	}

	// Reusing the pairing code must fail.
	resp, _ = http.Post(srv.URL+"/v1/ops/pair/exchange", "application/json", bytes.NewReader(body))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected reused code to fail 401, got %d", resp.StatusCode)
	}

	authReq := func(method, path string, r io.Reader) *http.Response {
		req, _ := http.NewRequest(method, srv.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+redeemed.Token)
		if r != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Status includes seal_public_key and bots.
	resp = authReq(http.MethodGet, "/v1/ops/status", nil)
	var st commonopsapi.Status
	_ = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(st.Bots) != 1 || st.SealPublicKey == "" {
		t.Fatalf("unexpected status: code=%d st=%+v", resp.StatusCode, st)
	}

	// Plaintext secret PUT must be rejected.
	resp = authReq(http.MethodPut, "/v1/ops/bots/b1/secrets/llm", strings.NewReader(`{"algorithm":"plain","ciphertext":"sk-1"}`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-sealed secret, got %d", resp.StatusCode)
	}

	// Sealed envelope write must succeed and decrypt cleanly in store.
	pubBytes, _ := base64.StdEncoding.DecodeString(st.SealPublicKey)
	sealed, err := secret.Seal(pubBytes, "sk-remote-99")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(commonopsapi.SetSecretRequest{
		Algorithm:  secret.SealAlgorithm,
		Ciphertext: base64.StdEncoding.EncodeToString(sealed),
	})
	resp = authReq(http.MethodPut, "/v1/ops/bots/b1/secrets/llm", bytes.NewReader(payload))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for sealed put, got %d", resp.StatusCode)
	}
	got, err := secStore.Get("b1", "llm")
	if err != nil || got != "sk-remote-99" {
		t.Fatalf("expected sk-remote-99, got %q err=%v", got, err)
	}

	// Bundle export/import.
	resp = authReq(http.MethodGet, "/v1/ops/bots/b1/bundle", nil)
	expBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(expBytes) != "gz-bytes" {
		t.Fatalf("unexpected exported bundle: %q", string(expBytes))
	}
	resp = authReq(http.MethodPost, "/v1/ops/bots/b1/bundle", bytes.NewReader([]byte("new-gz")))
	_ = resp.Body.Close()
	if string(backend.bundle) != "new-gz" {
		t.Fatalf("expected imported bundle 'new-gz', got %q", string(backend.bundle))
	}

	// Revoke token -> subsequent calls must return 401.
	resp = authReq(http.MethodDelete, "/v1/ops/tokens/"+redeemed.TokenID, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on revoke, got %d", resp.StatusCode)
	}
	resp = authReq(http.MethodGet, "/v1/ops/status", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoke, got %d", resp.StatusCode)
	}
}

func TestPushBotRejectsOversizedBody(t *testing.T) {
	dir := t.TempDir()
	mk := make([]byte, 32)
	pk := make([]byte, 32)
	_, _ = rand.Read(mk)
	_, _ = rand.Read(pk)
	secStore, err := secret.NewService(secret.Config{
		DBPath:     filepath.Join(dir, "secret.db"),
		MasterKey:  mk,
		PrivateKey: pk,
	})
	if err != nil {
		t.Fatalf("open secret store: %v", err)
	}
	defer func() { _ = secStore.Close() }()
	tokStore, err := opsapi.OpenTokenStore(filepath.Join(dir, "ops_tokens.json"))
	if err != nil {
		t.Fatalf("open token store: %v", err)
	}
	issued, err := tokStore.Issue("test")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	backend := &fakeBackend{}
	srv := httptest.NewServer(opsapi.NewHandler(opsapi.Options{
		Bots:    backend,
		Bundles: backend,
		Secrets: secStore,
		Tokens:  tokStore,
		Pair:    opsapi.NewPairManager(tokStore),
		Version: "test",
	}))
	defer srv.Close()

	body := bytes.Repeat([]byte("a"), testMaxJSONBodyBytes+1)
	req, err := http.NewRequest(http.MethodPut, srv.URL+"/v1/ops/bots/alpha", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+issued.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized push, got %d", resp.StatusCode)
	}
}

func TestCheckBotEndpoint(t *testing.T) {
	dir := t.TempDir()
	tokStore, err := opsapi.OpenTokenStore(filepath.Join(dir, "ops_tokens.json"))
	if err != nil {
		t.Fatalf("open token store: %v", err)
	}
	issued, err := tokStore.Issue("test")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	backend := &fakeBackend{
		checkFn: func(id string, raw []byte) error {
			if id == "bad" || strings.Contains(string(raw), "bad") {
				return errors.New("missing secret: openai_key")
			}
			return nil
		},
	}
	srv := httptest.NewServer(opsapi.NewHandler(opsapi.Options{
		Bots:    backend,
		Tokens:  tokStore,
		Pair:    opsapi.NewPairManager(tokStore),
		Version: "test",
	}))
	defer srv.Close()

	doCheck := func(id, body string) *http.Response {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/ops/bots/"+id+"/check", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+issued.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	okPayload, _ := json.Marshal(commonopsapi.BotCheckRequest{DefinitionYAML: "id: alpha\n"})
	resp := doCheck("alpha", string(okPayload))
	var okResp commonopsapi.BotCheckResponse
	_ = json.NewDecoder(resp.Body).Decode(&okResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !okResp.Valid || okResp.ID != "alpha" || okResp.Error != "" {
		t.Fatalf("unexpected valid check response: status=%d resp=%+v", resp.StatusCode, okResp)
	}

	badPayload, _ := json.Marshal(commonopsapi.BotCheckRequest{DefinitionYAML: "bad\n"})
	resp = doCheck("alpha", string(badPayload))
	var badResp commonopsapi.BotCheckResponse
	_ = json.NewDecoder(resp.Body).Decode(&badResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || badResp.Valid || !strings.Contains(badResp.Error, "openai_key") {
		t.Fatalf("unexpected invalid check response: status=%d resp=%+v", resp.StatusCode, badResp)
	}
}
