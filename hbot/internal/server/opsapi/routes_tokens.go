package opsapi

import (
	"net/http"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

// registerTokenRoutes 注册管理员令牌列表查询、签发与吊销路由。
func registerTokenRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /v1/ops/tokens", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, commonopsapi.TokenListResponse{Tokens: opts.Tokens.List()})
	})
	mux.HandleFunc("POST /v1/ops/tokens", func(w http.ResponseWriter, r *http.Request) {
		var req commonopsapi.IssueTokenRequest
		_ = decodeJSONOptional(r, &req)
		issued, err := opts.Tokens.Issue(req.Label)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, issued)
	})
	mux.HandleFunc("DELETE /v1/ops/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Tokens.Revoke(id); err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "revoked": true})
	})
}
