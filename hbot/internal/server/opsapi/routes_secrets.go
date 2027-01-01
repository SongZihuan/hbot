package opsapi

import (
	"encoding/base64"
	"net/http"
	"strings"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/secret"
)

// registerSecretRoutes 注册 X25519 公钥查询与密文凭据管理路由。
func registerSecretRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /v1/ops/secrets/public-key", func(w http.ResponseWriter, _ *http.Request) {
		if opts.Secrets == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		writeJSON(w, http.StatusOK, commonopsapi.SealPublicKeyResponse{
			Algorithm: secret.SealAlgorithm,
			PublicKey: base64.StdEncoding.EncodeToString(opts.Secrets.PublicKey()),
		})
	})
	mux.HandleFunc("GET /v1/ops/bots/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		if opts.Secrets == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		writeJSON(w, http.StatusOK, commonopsapi.SecretListResponse{Secrets: opts.Secrets.ListNames(r.PathValue("id"))})
	})
	mux.HandleFunc("PUT /v1/ops/bots/{id}/secrets/{scope}", func(w http.ResponseWriter, r *http.Request) {
		if opts.Secrets == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		var req commonopsapi.SetSecretRequest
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
		if err := opts.Secrets.SetSealed(botID, scope, sealed); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "scope": scope, "stored": true})
	})
	mux.HandleFunc("DELETE /v1/ops/bots/{id}/secrets/{scope}", func(w http.ResponseWriter, r *http.Request) {
		if opts.Secrets == nil {
			writeError(w, http.StatusServiceUnavailable, "secret store unavailable")
			return
		}
		botID := r.PathValue("id")
		scope := r.PathValue("scope")
		if err := opts.Secrets.Delete(botID, scope); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "scope": scope, "deleted": true})
	})
}
