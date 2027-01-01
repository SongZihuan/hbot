package opsapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// BotManager defines the bot lifecycle and definition operations exposed via /v1/ops/bots*.
type BotManager interface {
	ListBots() []opsproto.BotInfo
	StartBot(id string) error
	StopBot(id string) error
	RestartBot(id string) error
	GetBot(id string) (config.BotConfig, error)
	PushBot(id string, raw []byte) error
	DeleteBot(id string) error
}

// BundleStore defines the light state bundle export and import operations exposed via /v1/ops/bots/{id}/bundle.
type BundleStore interface {
	ExportBotBundle(botID string, w io.Writer) error
	ImportBotBundle(botID string, r io.Reader) error
}

// SecretStore defines the credential operations exposed via /v1/ops/secrets* and /v1/ops/bots/{id}/secrets*.
type SecretStore interface {
	PublicKey() []byte
	ListNames(botID string) []string
	SetSealed(botID, scope string, sealed []byte) error
	Delete(botID, scope string) error
}

// Options configures the Ops HTTP handler.
type Options struct {
	Bots      BotManager
	Bundles   BundleStore
	Secrets   SecretStore
	Tokens    *TokenStore
	Pair      *PairManager
	Version   string
	OpsAddr   string
	StartedAt time.Time
	ReadLogs  func(ctx context.Context, lines int, w io.Writer) error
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
