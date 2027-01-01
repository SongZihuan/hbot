package ops_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	clientops "github.com/SongZihuan/hbot/hbot/internal/client/ops"
	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/secret"
)

func TestClientSealedSecretAndBundle(t *testing.T) {
	dir := t.TempDir()
	mk := make([]byte, 32)
	pk := make([]byte, 32)
	_, _ = rand.Read(mk)
	_, _ = rand.Read(pk)
	store, err := secret.NewService(secret.Config{
		DBPath:     filepath.Join(dir, "secret.db"),
		MasterKey:  mk,
		PrivateKey: pk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ops/secrets/public-key", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"algorithm":  secret.SealAlgorithm,
			"public_key": base64.StdEncoding.EncodeToString(store.PublicKey()),
		})
	})
	mux.HandleFunc("PUT /v1/ops/bots/b1/secrets/llm", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Algorithm  string `json:"algorithm"`
			Ciphertext string `json:"ciphertext"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sealed, err := base64.StdEncoding.DecodeString(req.Ciphertext)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := store.SetSealed("b1", "llm", sealed); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	var uploaded []byte
	mux.HandleFunc("GET /v1/ops/bots/b1/bundle", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("bundle-data"))
	})
	mux.HandleFunc("POST /v1/ops/bots/b1/bundle", func(w http.ResponseWriter, r *http.Request) {
		uploaded, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli, err := clientops.New(srv.URL, "tok-123", 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := cli.SetSecret(ctx, "b1", "llm", "sk-client-sealed"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	got, err := store.Get("b1", "llm")
	if err != nil || got != "sk-client-sealed" {
		t.Fatalf("expected sk-client-sealed, got %q err=%v", got, err)
	}

	outFile := filepath.Join(dir, "out.tar.gz")
	if err := cli.ExportBundle(ctx, "b1", outFile); err != nil {
		t.Fatalf("ExportBundle: %v", err)
	}
	data, _ := os.ReadFile(outFile)
	if !bytes.Equal(data, []byte("bundle-data")) {
		t.Fatalf("unexpected downloaded bundle: %q", string(data))
	}
	if err := cli.ImportBundle(ctx, "b1", outFile); err != nil {
		t.Fatalf("ImportBundle: %v", err)
	}
	if !bytes.Equal(uploaded, []byte("bundle-data")) {
		t.Fatalf("unexpected uploaded bundle: %q", string(uploaded))
	}
}

func TestClientCheckBot(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ops/bots/{id}/check", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req opsapi.BotCheckRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := r.PathValue("id")
		if strings.Contains(req.DefinitionYAML, "invalid") {
			_ = json.NewEncoder(w).Encode(opsapi.BotCheckResponse{
				ID:    id,
				Valid: false,
				Error: "invalid provider",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(opsapi.BotCheckResponse{
			ID:    id,
			Valid: true,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli, err := clientops.New(srv.URL, "tok-123", 0)
	if err != nil {
		t.Fatal(err)
	}
	okResp, err := cli.CheckBot(context.Background(), "alpha", []byte("id: alpha\n"))
	if err != nil || !okResp.Valid || okResp.ID != "alpha" {
		t.Fatalf("unexpected ok CheckBot: resp=%+v err=%v", okResp, err)
	}
	badResp, err := cli.CheckBot(context.Background(), "alpha", []byte("invalid"))
	if err != nil || badResp.Valid || badResp.Error != "invalid provider" {
		t.Fatalf("unexpected bad CheckBot: resp=%+v err=%v", badResp, err)
	}
}
