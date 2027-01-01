package opsapi

import (
	"net/http"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// registerBundleRoutes 注册轻状态包导出与导入路由。
func registerBundleRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /v1/ops/bots/{id}/bundle", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bundles == nil {
			writeError(w, http.StatusServiceUnavailable, "bundle store unavailable")
			return
		}
		botID := r.PathValue("id")
		if err := config.ValidateBotID(botID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+botID+`.tar.gz"`)
		if err := opts.Bundles.ExportBotBundle(botID, w); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	})
	mux.HandleFunc("POST /v1/ops/bots/{id}/bundle", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bundles == nil {
			writeError(w, http.StatusServiceUnavailable, "bundle store unavailable")
			return
		}
		botID := r.PathValue("id")
		if err := config.ValidateBotID(botID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		body := http.MaxBytesReader(w, r.Body, maxBundleBodyBytes)
		if err := opts.Bundles.ImportBotBundle(botID, body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_id": botID, "imported": true})
	})
}
