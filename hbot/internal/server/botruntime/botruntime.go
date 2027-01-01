package botruntime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// BotInfo summarizes a configured bot and its live runtime status.
type BotInfo struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// Options configures a botruntime Runtime.
type Options struct {
	HomeDir    string
	ConfigPath string
	LogWriter  io.Writer
}

// Runtime manages config, secret store, and 0..N botcore instances with per-bot locks.
type Runtime struct {
	cfg     *config.Config
	secrets *secret.Service
	logger  *slog.Logger

	mu      sync.Mutex
	lifeMu  sync.RWMutex           // Close 独占；单 Bot 操作共享，避免停机与启停交错
	botMuMu sync.Mutex             // 保护 botMu
	botMu   map[string]*sync.Mutex // 每个 bot_id 一把锁，避免状态包传输堵住其他 Bot 启动
	active  map[string]*activeBot
	botCfgs map[string]config.BotConfig
	failed  map[string]string // 启动失败的 bot_id -> 原因；成功启动后删除
	runCtx  context.Context
	started bool
	closed  bool
}

// OpenSecretStore loads or initializes keys and opens <homeDir>/data/secret.db.
func OpenSecretStore(homeDir string) (*secret.Service, error) {
	masterKey, privKey, err := config.EnsureSecretKeys(homeDir)
	if err != nil {
		return nil, err
	}
	return secret.NewService(secret.Config{
		DBPath:     filepath.Join(homeDir, "data", "secret.db"),
		MasterKey:  masterKey,
		PrivateKey: privKey,
	})
}

// New creates a Runtime without starting any bot instances yet.
func New(opts Options) (*Runtime, error) {
	cfg, err := config.Load(opts.HomeDir, opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	secrets, err := OpenSecretStore(cfg.HomeDir)
	if err != nil {
		return nil, err
	}
	logOut := opts.LogWriter
	if logOut == nil {
		logOut = os.Stderr
	}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	botCfgs := make(map[string]config.BotConfig, len(cfg.Bots))
	for _, bc := range cfg.Bots {
		botCfgs[bc.ID] = bc
	}
	failed := make(map[string]string, len(cfg.BotErrors))
	for id, reason := range cfg.BotErrors {
		failed[id] = reason
		logger.Error("botruntime: bot config failed", "bot_id", id, "err", reason)
	}
	return &Runtime{
		cfg:     cfg,
		secrets: secrets,
		logger:  logger,
		active:  make(map[string]*activeBot),
		botCfgs: botCfgs,
		botMu:   make(map[string]*sync.Mutex),
		failed:  failed,
	}, nil
}

// Start 逐个初始化并启动配置中的 Bot。
//
// 单个 Bot 失败时只标记该 Bot 为 failed 并记录原因，Start 仍返回 nil，
// 以便 Server 与 Ops 继续运行。bots 为空时直接成功。
func (r *Runtime) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.started || r.closed {
		r.mu.Unlock()
		return fmt.Errorf("botruntime: already started or closed")
	}
	r.started = true
	r.runCtx = ctx
	bots := append([]config.BotConfig(nil), r.cfg.Bots...)
	r.mu.Unlock()

	for _, bc := range bots {
		unlock := r.lockBotOp(bc.ID)
		if r.isClosed() {
			unlock()
			return nil
		}
		current, err := r.lookupBotConfig(bc.ID)
		if err != nil {
			unlock()
			continue
		}
		err = r.launchBot(ctx, current)
		if err != nil && r.isBotRunning(current.ID) {
			// 并发的 StartBot 可能已经把该 Bot 拉起；不要覆盖成 failed。
			r.clearBotFailure(current.ID)
		} else if err != nil {
			r.recordBotFailure(current.ID, err)
		}
		unlock()
	}
	return nil
}

// Close closes all running bots concurrently, releases file locks, and closes the secret store.
func (r *Runtime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()

	r.lifeMu.Lock()
	defer r.lifeMu.Unlock()

	botsErr := r.closeAllBots()
	secErr := r.secrets.Close()
	if botsErr != nil {
		return botsErr
	}
	return secErr
}

// Config returns the resolved server configuration.
func (r *Runtime) Config() *config.Config { return r.cfg }

// Secrets returns the opened encrypted SQLite secret store.
func (r *Runtime) Secrets() *secret.Service { return r.secrets }

// lockBotOp 取得指定 Bot 的操作锁，并阻止与 [Runtime.Close] 交错。
//
// 返回的函数释放该 Bot 锁与生命周期读锁。不同 bot_id 的操作可以并行。
func (r *Runtime) lockBotOp(id string) func() {
	r.lifeMu.RLock()
	r.botMuMu.Lock()
	m := r.botMu[id]
	if m == nil {
		m = &sync.Mutex{}
		r.botMu[id] = m
	}
	r.botMuMu.Unlock()
	m.Lock()
	return func() {
		m.Unlock()
		r.lifeMu.RUnlock()
	}
}
