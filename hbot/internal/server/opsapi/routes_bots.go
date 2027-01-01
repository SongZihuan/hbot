package opsapi

import (
	"io"
	"net/http"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func registerBotRoutes(mux *http.ServeMux, opts Options) {
	mux.HandleFunc("GET /v1/ops/bots", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"bots": opts.Controller.ListBots()})
	})
	mux.HandleFunc("GET /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		bc, err := opts.Controller.GetBot(r.PathValue("id"))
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
	mux.HandleFunc("DELETE /v1/ops/bots/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.DeleteBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "delete", "ok": true})
	})
	mux.HandleFunc("POST /v1/ops/bots/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.StartBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "start", "ok": true})
	})
	mux.HandleFunc("POST /v1/ops/bots/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.StopBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "stop", "ok": true})
	})
	mux.HandleFunc("POST /v1/ops/bots/{id}/restart", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := opts.Controller.RestartBot(id); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "action": "restart", "ok": true})
	})
}
