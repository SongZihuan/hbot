package opsapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/botruntime"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// Controller defines the server-side operations exposed by /v1/ops/*.
// *botruntime.Runtime satisfies this interface.
type Controller interface {
	Secrets() *secret.Service
	ListBots() []botruntime.BotInfo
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
	Bots          []botruntime.BotInfo `json:"bots"`
	SealPublicKey string        `json:"seal_public_key,omitempty"`
}

// NewHandler constructs the HTTP handler serving /healthz and /v1/ops/*.
func NewHandler(opts Options) http.Handler {
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = config.Version
	}
	startedAt := opts.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}

	root := http.NewServeMux()
	registerPublicRoutes(root, opts)

	authed := http.NewServeMux()
	registerStatusRoutes(authed, opts, version, startedAt)
	registerTokenRoutes(authed, opts)
	registerBotRoutes(authed, opts)
	registerSecretRoutes(authed, opts)
	registerBundleRoutes(authed, opts)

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
