package opsapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	commonopsapi "github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// BotManager 定义 `/v1/ops/bots*` 所需的 Bot 生命周期与定义管理能力。
type BotManager interface {
	ListBots() []commonopsapi.BotInfo
	StartBot(id string) error
	StopBot(id string) error
	RestartBot(id string) error
	GetBot(id string) (config.BotConfig, error)
	CheckBot(id string, raw []byte) error
	PushBot(id string, raw []byte) error
	DeleteBot(id string) error
}

// BundleStore 定义 `/v1/ops/bots/{id}/bundle` 所需的轻状态包导出与导入能力。
type BundleStore interface {
	ExportBotBundle(botID string, w io.Writer) error
	ImportBotBundle(botID string, r io.Reader) error
}

// SecretStore 定义 `/v1/ops/secrets*` 与 `/v1/ops/bots/{id}/secrets*` 所需的密文凭据能力。
type SecretStore interface {
	PublicKey() []byte
	ListNames(botID string) []string
	SetSealed(botID, scope string, sealed []byte) error
	Delete(botID, scope string) error
}

// Options 配置 [NewHandler] 构建的 Ops HTTP 控制面处理器。
type Options struct {
	// Bots 提供 Bot 查询、定义更新与单实例启停/重启；为 nil 时对应路由返回 503。
	Bots BotManager
	// Bundles 提供轻状态包流式导出与导入；为 nil 时对应路由返回 503。
	Bundles BundleStore
	// Secrets 提供 X25519 公钥查询与密文凭据读写删；为 nil 时对应路由返回 503。
	Secrets SecretStore
	// Tokens 管理持久化管理员令牌与 Bearer 校验。
	Tokens *TokenStore
	// Pair 管理仅存内存的一次性配对码兑换。
	Pair *PairManager
	// Version 是 `/v1/ops/status` 返回的版本号；为空时默认使用 [config.Version]。
	Version string
	// OpsAddr 是当前控制面监听地址，用于状态响应回显。
	OpsAddr string
	// StartedAt 是控制面启动 UTC 时间；为零值时取当前 UTC 时间。
	StartedAt time.Time
	// ReadLogs 用于读取服务端日志末尾行；为 nil 时 `/v1/ops/logs` 返回 404。
	ReadLogs func(ctx context.Context, lines int, w io.Writer) error
}

// NewHandler 装配服务 `/healthz` 与 `/v1/ops/*` 的 HTTP 处理器。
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

// requireBearer 包装 next，校验请求头中的 Bearer 管理员令牌是否有效且未被吊销。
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
