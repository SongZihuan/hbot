package opsapi

import (
	"io"
	"net/http"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// registerBotRoutes 注册 Bot 列表、定义读写删以及启停/重启控制路由。
func registerBotRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /v1/ops/bots", func(w http.ResponseWriter, _ *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		writeJSON(w, http.StatusOK, commonopsapi.BotListResponse{Bots: opts.Bots.ListBots()})
	})
	mux.HandleFunc("GET /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		id := r.PathValue("id")
		if err := config.ValidateBotID(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		bc, err := opts.Bots.GetBot(id)
		if err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		raw, err := config.MarshalBotYAML(bc)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})
	mux.HandleFunc("PUT /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		id := r.PathValue("id")
		if err := config.ValidateBotID(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := opts.Bots.PushBot(id, raw); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "push", "ok": true})
	})
	mux.HandleFunc("DELETE /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		id := r.PathValue("id")
		if err := config.ValidateBotID(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := opts.Bots.DeleteBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "delete", "ok": true})
	})
	registerBotCheckRoute(mux, opts)
	registerBotActionRoute(mux, opts, "start", func(b BotManager, id string) error { return b.StartBot(id) })
	registerBotActionRoute(mux, opts, "stop", func(b BotManager, id string) error { return b.StopBot(id) })
	registerBotActionRoute(mux, opts, "restart", func(b BotManager, id string) error { return b.RestartBot(id) })
}

// registerBotCheckRoute 注册 `POST /v1/ops/bots/{id}/check` 远程校验路由。
//
// 复用 [BotManager.CheckBot] 的解析与校验规则，仅返回校验结果，不写库也不启停 Bot。
func registerBotCheckRoute(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("POST /v1/ops/bots/{id}/check", func(w http.ResponseWriter, r *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		var req commonopsapi.BotCheckRequest
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		id := r.PathValue("id")
		if err := opts.Bots.CheckBot(id, []byte(req.DefinitionYAML)); err != nil {
			writeJSON(w, http.StatusOK, commonopsapi.BotCheckResponse{
				ID:    id,
				Valid: false,
				Error: err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, commonopsapi.BotCheckResponse{
			ID:    id,
			Valid: true,
		})
	})
}

// registerBotActionRoute 注册单个 Bot 的动作型 POST 路由（start / stop / restart）。
func registerBotActionRoute(mux *http.ServeMux, opts Options, action string, run func(BotManager, string) error) {
	mux.HandleFunc("POST /v1/ops/bots/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
		if opts.Bots == nil {
			writeError(w, http.StatusServiceUnavailable, "bot manager unavailable")
			return
		}
		id := r.PathValue("id")
		if err := run(opts.Bots, id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": action, "ok": true})
	})
}
