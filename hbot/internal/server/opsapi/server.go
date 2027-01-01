package opsapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

const (
	maxJSONBodyBytes   = 256 << 10
	maxBundleBodyBytes = 256 << 20
)

// Controller defines the server-side operations exposed by /v1/ops/*.
// *app.App satisfies this interface.
type Controller interface {
	Secrets() *secret.Service
	ListBots() []app.BotInfo
	StartBot(id string) error
	StopBot(id string) error
	RestartBot(id string) error
	GetBot(id string) (config.BotConfig, error)
	PushBot(id string, raw []byte) error
	DeleteBot(id string) error
	ExportBotBundle(botID string, w io.Writer) error
	ImportBotBundle(botID string, r io.Reader) error
}

// Options configures the Ops HTTP handler.
type Options struct {
	Controller Controller
	Tokens     *TokenStore
	Pair       *PairManager
	Version    string
	OpsAddr    string
	StartedAt  time.Time
	ReadLogs   func(ctx context.Context, lines int, w io.Writer) error
}

// StatusResponse is returned by GET /v1/ops/status.
type StatusResponse struct {
	Status        string        `json:"status"`
	Version       string        `json:"version"`
	StartedAt     time.Time     `json:"started_at"`
	OpsAddr       string        `json:"ops_addr,omitempty"`
	Bots          []app.BotInfo `json:"bots"`
	SealPublicKey string        `json:"seal_public_key,omitempty"`
}

// NewHandler constructs the HTTP handler serving /healthz and /v1/ops/*.
func NewHandler(opts Options) http.Handler {
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = app.Version
	}
	startedAt := opts.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	root.HandleFunc("POST /v1/ops/pair/exchange", func(w http.ResponseWriter, r *http.Request) {
		if opts.Pair == nil {
			writeError(w, http.StatusServiceUnavailable, "pairing disabled")
			return
		}
		var req PairRedeemRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := opts.Pair.Redeem(req)
		if err != nil {
			var pe *pairError
			if errors.As(err, &pe) {
				writeError(w, pe.status, pe.msg)
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	authed := http.NewServeMux()
	authed.HandleFunc("GET /v1/ops/status", func(w http.ResponseWriter, _ *http.Request) {
		resp := StatusResponse{
			Status:    "running",
			Version:   version,
			StartedAt: startedAt,
			OpsAddr:   opts.OpsAddr,
		}
		if opts.Controller != nil {
			resp.Bots = opts.Controller.ListBots()
			if s := opts.Controller.Secrets(); s != nil {
				resp.SealPublicKey = base64.StdEncoding.EncodeToString(s.PublicKey())
			}
		}
		writeJSON(w, http.StatusOK, resp)
	})

	authed.HandleFunc("GET /v1/ops/tokens", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"tokens": opts.Tokens.List()})
	})
	authed.HandleFunc("POST /v1/ops/tokens", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Label string `json:"label"`
		}
		_ = decodeJSONOptional(r, &req)
		issued, err := opts.Tokens.Issue(req.Label)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, issued)
	})
	authed.HandleFunc("DELETE /v1/ops/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Tokens.Revoke(id); err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "revoked": true})
	})

	authed.HandleFunc("GET /v1/ops/bots", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"bots": opts.Controller.ListBots()})
	})
	authed.HandleFunc("GET /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		bc, err := opts.Controller.GetBot(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		raw, err := app.MarshalBotYAML(bc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})
	authed.HandleFunc("PUT /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		id := r.PathValue("id")
		if err := opts.Controller.PushBot(id, raw); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "push", "ok": true})
	})
	authed.HandleFunc("DELETE /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.DeleteBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "delete", "ok": true})
	})
	authed.HandleFunc("POST /v1/ops/bots/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.StartBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "start", "ok": true})
	})
	authed.HandleFunc("POST /v1/ops/bots/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.StopBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "stop", "ok": true})
	})
	authed.HandleFunc("POST /v1/ops/bots/{id}/restart", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.RestartBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "restart", "ok": true})
	})

	authed.HandleFunc("GET /v1/ops/secrets/public-key", func(w http.ResponseWriter, _ *http.Request) {
		s := opts.Controller.Secrets()
		if s == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"algorithm":  secret.SealAlgorithm,
			"public_key": base64.StdEncoding.EncodeToString(s.PublicKey()),
		})
	})
	authed.HandleFunc("GET /v1/ops/bots/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		s := opts.Controller.Secrets()
		if s == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"secrets": s.ListNames(r.PathValue("id"))})
	})
	authed.HandleFunc("PUT /v1/ops/bots/{id}/secrets/{scope}", func(w http.ResponseWriter, r *http.Request) {
		s := opts.Controller.Secrets()
		if s == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		var req struct {
			Algorithm  string `json:"algorithm"`
			Ciphertext string `json:"ciphertext"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.TrimSpace(req.Algorithm) != secret.SealAlgorithm {
			writeError(w, http.StatusBadRequest, "unsupported or missing encryption algorithm; sealed envelope required")
			return
		}
		sealed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.Ciphertext))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid base64 ciphertext")
			return
		}
		botID := r.PathValue("id")
		scope := r.PathValue("scope")
		if err := s.SetSealed(botID, scope, sealed); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "scope": scope, "stored": true})
	})
	authed.HandleFunc("DELETE /v1/ops/bots/{id}/secrets/{scope}", func(w http.ResponseWriter, r *http.Request) {
		s := opts.Controller.Secrets()
		if s == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		botID := r.PathValue("id")
		scope := r.PathValue("scope")
		if err := s.Delete(botID, scope); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "scope": scope, "deleted": true})
	})

	authed.HandleFunc("GET /v1/ops/bots/{id}/bundle", func(w http.ResponseWriter, r *http.Request) {
		botID := r.PathValue("id")
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+botID+`.tar.gz"`)
		if err := opts.Controller.ExportBotBundle(botID, w); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	})
	authed.HandleFunc("POST /v1/ops/bots/{id}/bundle", func(w http.ResponseWriter, r *http.Request) {
		botID := r.PathValue("id")
		body := http.MaxBytesReader(w, r.Body, maxBundleBodyBytes)
		if err := opts.Controller.ImportBotBundle(botID, body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "imported": true})
	})

	authed.HandleFunc("GET /v1/ops/logs", func(w http.ResponseWriter, r *http.Request) {
		if opts.ReadLogs == nil {
			writeError(w, http.StatusNotFound, "logs unavailable")
			return
		}
		lines := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("lines")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				lines = n
			}
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := opts.ReadLogs(r.Context(), lines, w); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	})

	root.Handle("/v1/ops/", requireBearer(opts.Tokens, authed))
	return root
}

func requireBearer(tokens *TokenStore, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokens == nil {
			writeError(w, http.StatusServiceUnavailable, "token store unavailable")
			return
		}
		authz := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if len(authz) <= len(prefix) || !strings.EqualFold(authz[:len(prefix)], prefix) {
			writeError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		if !tokens.Verify(authz[len(prefix):]) {
			writeError(w, http.StatusUnauthorized, "invalid or revoked token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(r *http.Request, out any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBodyBytes))
	if err := dec.Decode(out); err != nil {
		return err
	}
	return nil
}

func decodeJSONOptional(r *http.Request, out any) error {
	if r.Body == nil {
		return nil
	}
	defer func() { _ = r.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes))
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return err
	}
	return json.Unmarshal(raw, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
