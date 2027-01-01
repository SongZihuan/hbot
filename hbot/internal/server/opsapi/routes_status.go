package opsapi

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

// registerPublicRoutes 注册无需 Bearer 鉴权的公开健康检查与配对兑换路由。
func registerPublicRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /v1/ops/pair/exchange", func(w http.ResponseWriter, r *http.Request) {
		if opts.Pair == nil {
			writeError(w, http.StatusServiceUnavailable, "pairing disabled")
			return
		}
		var req commonopsapi.PairRedeemRequest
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
}

// registerStatusRoutes 注册服务端状态查询与日志尾读路由。
func registerStatusRoutes(mux *http.ServeMux, opts Options, version string, startedAt time.Time) {
	mux.HandleFunc("GET /v1/ops/status", func(w http.ResponseWriter, _ *http.Request) {
		resp := commonopsapi.Status{
			Status:    "running",
			Version:   version,
			StartedAt: startedAt,
			OpsAddr:   opts.OpsAddr,
		}
		if opts.Bots != nil {
			resp.Bots = opts.Bots.ListBots()
		}
		if opts.Secrets != nil {
			resp.SealPublicKey = base64.StdEncoding.EncodeToString(opts.Secrets.PublicKey())
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("GET /v1/ops/logs", func(w http.ResponseWriter, r *http.Request) {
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
}
