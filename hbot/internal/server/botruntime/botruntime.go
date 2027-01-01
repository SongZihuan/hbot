package botruntime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

// Options 配置 [Runtime] 的宿主目录、配置文件路径与日志输出目标。
type Options struct {
	// HomeDir 是宿主根目录覆写；为空时按 [config.ResolvePaths] 解析。
	HomeDir string
	// ConfigPath 是 `config.yaml` 路径覆写；为空时按 [config.ResolvePaths] 解析。
	ConfigPath string
	// LogWriter 是运行日志写入目标；为 nil 时输出到标准错误。
	LogWriter io.Writer
}

// Runtime 管理服务端启动配置、加密密钥库、数据库中的 Bot 定义与 0..N 个带文件锁的 botcore 实例。
type Runtime struct {
	// cfg 是启动时加载的服务端底座启动配置。
	cfg *config.Config
	// secrets 是已打开的加密 SQLite 凭据库。
	secrets *secret.Service
	// logger 是运行时共用的结构化日志器。
	logger *slog.Logger

	// mu 保护 active、botCfgs、desired、loadErrors、failed、runCtx、started 与 closed 字段。
	mu sync.Mutex
	// lifeMu 由 [Runtime.Close] 独占，单 Bot 操作共享读锁，防止停机与启停交错。
	lifeMu sync.RWMutex
	// botMuMu 保护 botMu 映射的惰性创建。
	botMuMu sync.Mutex
	// botMu 为每个 bot_id 提供独立操作锁，避免单 Bot 状态包传输阻塞其他 Bot。
	botMu map[string]*sync.Mutex
	// active 保存当前已启动且持有 `.lock` 文件锁的 Bot 实例。
	active map[string]*activeBot
	// botCfgs 保存当前从 `state.db` 加载或新 push 的 Bot 定义，键为 bot_id。
	botCfgs map[string]config.BotConfig
	// desired 保存每个 Bot 在数据库中记录的用户期望启停状态，键为 bot_id。
	desired map[string]desiredState
	// loadErrors 记录启动扫描或导入时单个 Bot 定义损坏的原因，键为 bot_id。
	loadErrors map[string]string
	// failed 记录加载或启动失败的 bot_id 及其原因，成功启动后移除。
	failed map[string]string
	// runCtx 是 [Runtime.Start] 传入的运行期上下文，供后续单 Bot 启动复用。
	runCtx context.Context
	// started 标记 [Runtime.Start] 是否已被调用。
	started bool
	// closed 标记 [Runtime.Close] 是否已开始执行。
	closed bool
}

// OpenSecretStore 加载或生成密钥文件并打开 `<homeDir>/data/secret.db`。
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

// New 加载底座配置、打开密钥库并从各个 Bot 的 `state.db` 扫描已保存的 Bot 定义。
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
	recs, loadErrs, err := scanBotDefinitions(cfg.HomeDir)
	if err != nil {
		_ = secrets.Close()
		return nil, err
	}
	botCfgs := make(map[string]config.BotConfig, len(recs))
	desired := make(map[string]desiredState, len(recs))
	for _, rec := range recs {
		botCfgs[rec.cfg.ID] = rec.cfg
		desired[rec.cfg.ID] = rec.desired
	}
	failed := make(map[string]string, len(loadErrs))
	for id, reason := range loadErrs {
		failed[id] = reason
		logger.Error("botruntime: bot definition failed to load", "bot_id", id, "err", reason)
	}
	return &Runtime{
		cfg:        cfg,
		secrets:    secrets,
		logger:     logger,
		active:     make(map[string]*activeBot),
		botCfgs:    botCfgs,
		desired:    desired,
		loadErrors: loadErrs,
		botMu:      make(map[string]*sync.Mutex),
		failed:     failed,
	}, nil
}

// Start 逐个初始化并启动数据库中期望状态为 [desiredStateRunning] 的 Bot。
//
// 单个 Bot 失败时只标记该 Bot 为 failed 并记录原因，Start 仍返回 nil，
// 以便服务端与 Ops 控制面继续运行。期望状态为 stopped 的 Bot 保持停止。
func (r *Runtime) Start(ctx context.Context) error {
	r.mu.Lock()
	if r.started || r.closed {
		r.mu.Unlock()
		return fmt.Errorf("botruntime: already started or closed")
	}
	r.started = true
	r.runCtx = ctx
	ids := make([]string, 0, len(r.botCfgs))
	for id := range r.botCfgs {
		if r.desired[id] == desiredStateRunning {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	r.mu.Unlock()

	for _, id := range ids {
		unlock := r.lockBotOp(id)
		if r.isClosed() {
			unlock()
			return nil
		}
		current, err := r.lookupBotConfig(id)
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

// Close 并发关闭全部运行中的 Bot、释放单实例文件锁并关闭密钥库。
//
// 重复调用是安全的；若多个关闭步骤出错，返回 Bot 关闭错误或密钥库关闭错误。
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

// Config 返回已解析的服务端启动配置。
func (r *Runtime) Config() *config.Config { return r.cfg }

// Secrets 返回已打开的加密 SQLite 密钥库服务。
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
