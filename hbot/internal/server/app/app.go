package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/bots"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// Version is injected at build time or defaults to dev.
const Version = "0.2.0-dev"

// BotInfo summarizes a configured bot and its live runtime status.
type BotInfo struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// RunOptions configures an embedded or daemonized host run.
type RunOptions struct {
	HomeDir    string
	ConfigPath string
	LogWriter  io.Writer
	OnReady    func(botIDs []string)
}

// App is the stateful server assembly controller managing config, secrets, and 1..N bots.
type App struct {
	cfg     *config.Config
	secrets *secret.Service
	mgr     *bots.Manager
	logger  *slog.Logger

	mu      sync.Mutex
	lifeMu  sync.RWMutex           // Stop 独占；单 Bot 操作共享，避免停机与启停交错
	botMuMu sync.Mutex             // 保护 botMu
	botMu   map[string]*sync.Mutex // 每个 bot_id 一把锁，避免状态包传输堵住其他 Bot 启动
	runCtx  context.Context
	botCfgs map[string]config.BotConfig
	failed  map[string]string // 启动失败的 bot_id -> 原因；成功启动后删除
	started bool
	stopped bool
}

// Init initializes ~/.hbot/ and writes default config.yaml.
func Init(homeOverride, configOverride string, force bool) (string, error) {
	homeDir, configPath, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return "", err
	}
	if err := config.SaveDefault(homeDir, configPath, force); err != nil {
		return "", err
	}
	return configPath, nil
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

// New creates a stateful App without starting any bot instances yet.
func New(opts RunOptions) (*App, error) {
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
		logger.Error("app: bot config failed", "bot_id", id, "err", reason)
	}
	return &App{
		cfg:     cfg,
		secrets: secrets,
		mgr:     bots.NewManager(),
		logger:  logger,
		botCfgs: botCfgs,
		botMu:   make(map[string]*sync.Mutex),
		failed:  failed,
	}, nil
}

// lockBotOp 取得指定 Bot 的操作锁，并阻止与 [App.Stop] 交错。
//
// 返回的函数释放该 Bot 锁与生命周期读锁。不同 bot_id 的操作可以并行。
func (a *App) lockBotOp(id string) func() {
	a.lifeMu.RLock()
	a.botMuMu.Lock()
	m := a.botMu[id]
	if m == nil {
		m = &sync.Mutex{}
		a.botMu[id] = m
	}
	a.botMuMu.Unlock()
	m.Lock()
	return func() {
		m.Unlock()
		a.lifeMu.RUnlock()
	}
}

// Config returns the resolved server configuration.
func (a *App) Config() *config.Config { return a.cfg }

// Secrets returns the opened encrypted SQLite secret store.
func (a *App) Secrets() *secret.Service { return a.secrets }

// Stop stops all running bots and closes the secret store.
func (a *App) Stop() error {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	a.mu.Unlock()

	a.lifeMu.Lock()
	defer a.lifeMu.Unlock()

	mgrErr := a.mgr.StopAll()
	secErr := a.secrets.Close()
	if mgrErr != nil {
		return mgrErr
	}
	return secErr
}

// ListIDs returns sorted IDs of currently running/registered bots.
func (a *App) ListIDs() []string { return a.mgr.ListIDs() }

// Run starts all configured bots and blocks until ctx is cancelled.
func Run(ctx context.Context, homeOverride, configOverride string) error {
	return RunWithOptions(ctx, RunOptions{
		HomeDir:    homeOverride,
		ConfigPath: configOverride,
	})
}

// RunWithOptions starts all configured bots with customizable log output and readiness hook.
func RunWithOptions(ctx context.Context, opts RunOptions) error {
	a, err := New(opts)
	if err != nil {
		return err
	}
	defer func() { _ = a.Stop() }()
	if err := a.Start(ctx); err != nil {
		return err
	}
	if opts.OnReady != nil {
		opts.OnReady(a.ListIDs())
	}
	<-ctx.Done()
	return a.Stop()
}
