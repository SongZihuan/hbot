package botruntime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
	"github.com/thejerf/suture/v4"
)

// Options 配置 [Runtime] 的宿主目录、配置文件路径、日志输出与可选的 suture 监督器。
type Options struct {
	// HomeDir 是宿主根目录覆写；为空时按 [config.ResolvePaths] 解析。
	HomeDir string
	// ConfigPath 是 `config.yaml` 路径覆写；为空时按 [config.ResolvePaths] 解析。
	ConfigPath string
	// LogWriter 是运行日志写入目标；为 nil 时输出到标准错误。
	LogWriter io.Writer
	// Supervisor 可选；非空时将各 Bot 作为平级服务直接托管到该监督器。
	// 为空时由 [Runtime] 自建并在 [Runtime.Close] 时停止。
	Supervisor *suture.Supervisor
}

// Runtime 管理服务端启动配置、加密密钥库、数据库中的 Bot 定义与托管在 suture 中的 0..N 个 botcore 实例。
type Runtime struct {
	// cfg 是启动时加载的服务端底座启动配置。
	cfg *config.Config
	// secrets 是已打开的加密 SQLite 凭据库。
	secrets *secret.Service
	// logger 是运行时共用的结构化日志器。
	logger *slog.Logger
	// sup 是托管全部 Bot 服务的 suture 监督器。
	sup *suture.Supervisor
	// ownsSup 标记 sup 是否由 [Runtime] 自建并负责在 [Runtime.Close] 时停止。
	ownsSup bool

	// mu 保护 entries、running、botCfgs、desired、loadErrors、failed 与监督器状态字段。
	mu sync.Mutex
	// lifeMu 由 [Runtime.Close] 独占，单 Bot 操作共享读锁，防止停机与启停交错。
	lifeMu sync.RWMutex
	// botMuMu 保护 botMu 映射的惰性创建。
	botMuMu sync.Mutex
	// botMu 为每个 bot_id 提供独立操作锁，避免单 Bot 状态包传输阻塞其他 Bot。
	botMu map[string]*sync.Mutex
	// entries 保存当前已注册到 suture 监督器的 Bot 服务条目，键为 bot_id。
	entries map[string]*botEntry
	// running 保存已到达 Ready 状态的 Bot 及其最近就绪 UTC 时间，键为 bot_id。
	running map[string]time.Time
	// activeSeq 为每次 botService.Serve 调用分配单调递增序号，支持同 bot_id 交叠退出追踪。
	activeSeq uint64
	// activeServes 记录尚未完全退出（包括释放文件锁之前）的 Serve 调用序号到 bot_id 的映射。
	activeServes map[uint64]string
	// activeDrainCh 在 activeServes 从空变非空时创建，归零时关闭并置 nil，避免泄露等待器。
	activeDrainCh chan struct{}
	// botCfgs 保存当前从 `state.db` 加载或新 push 的 Bot 定义，键为 bot_id。
	botCfgs map[string]config.BotConfig
	// desired 保存每个 Bot 在数据库中记录的用户期望启停状态，键为 bot_id。
	desired map[string]desiredState
	// loadErrors 记录启动扫描或导入时单个 Bot 定义损坏的原因，键为 bot_id。
	loadErrors map[string]string
	// failed 记录加载或启动失败的 bot_id 及其原因，成功就绪或停用后移除。
	failed map[string]string
	// supStarted 标记自建监督器是否已启动后台服务循环。
	supStarted bool
	// supCancel 取消自建监督器的运行上下文。
	supCancel context.CancelFunc
	// supDone 接收自建监督器的退出结果。
	supDone <-chan error
	// shutdownErrs 收集停机或释放文件锁期间产生的真实错误。
	shutdownErrs []error
	// closed 标记 [Runtime.Close] 是否已开始执行。
	closed bool
	// closedCh 在 [Runtime.Close] 开始时关闭，用于唤醒等待启动结果的调用方。
	closedCh chan struct{}
	// serveBot 可选测试注入钩子；为 nil 时调用默认的 [Runtime.serveBotInstance]。
	serveBot func(ctx context.Context, bc config.BotConfig, onReady func()) error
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
	sup := opts.Supervisor
	ownsSup := sup == nil
	if ownsSup {
		sup = suture.New("botruntime", suture.Spec{
			Timeout: botStopTimeout + 5*time.Second,
			EventHook: func(ev suture.Event) {
				logger.Warn("botruntime: supervisor event", "event", ev.String())
			},
		})
	}
	return &Runtime{
		cfg:        cfg,
		secrets:    secrets,
		logger:     logger,
		sup:        sup,
		ownsSup:    ownsSup,
		entries:    make(map[string]*botEntry),
		running:    make(map[string]time.Time),
		botCfgs:    botCfgs,
		desired:    desired,
		loadErrors: loadErrs,
		botMu:      make(map[string]*sync.Mutex),
		failed:     failed,
		closedCh:   make(chan struct{}),
	}, nil
}

// Start 将数据库中期望状态为 [desiredStateRunning] 的 Bot 逐个加入 suture 监督器。
//
// 当使用宿主传入的 [Options.Supervisor] 时，仅向监督器注册服务而不阻塞，
// 待宿主调用监督器的 Serve 时与 Ops HTTP 并发启动。
// 当使用自建监督器时，会先拉起监督器再逐个启动并等待首次结果；
// 单个 Bot 失败时只记为 failed，Start 仍返回 nil。
func (r *Runtime) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return fmt.Errorf("botruntime: runtime is closed")
	}
	ids := make([]string, 0, len(r.botCfgs))
	for id := range r.botCfgs {
		if r.desired[id] == desiredStateRunning {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	ownsSup := r.ownsSup
	r.mu.Unlock()

	if ownsSup {
		if err := r.ensureOwnedSupStarted(ctx); err != nil {
			return err
		}
	}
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
		if ownsSup {
			_ = r.startBotLocked(current)
		} else {
			_, _ = r.addBotEntry(current)
		}
		unlock()
	}
	return nil
}

// Close 停止自建 suture 监督器（若有）、清空运行态映射并关闭密钥库。
//
// 重复调用是安全的；若停机或关闭步骤出错，将全部真实错误合并返回。
func (r *Runtime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	close(r.closedCh)
	supCancel := r.supCancel
	supDone := r.supDone
	ownsSup := r.ownsSup
	r.mu.Unlock()

	r.lifeMu.Lock()
	defer r.lifeMu.Unlock()

	var errs []error
	if ownsSup && supCancel != nil {
		if err := r.stopOwnedSupervisor(supCancel, supDone); err != nil {
			errs = append(errs, err)
		}
	}
	r.mu.Lock()
	r.entries = make(map[string]*botEntry)
	r.running = make(map[string]time.Time)
	errs = append(errs, r.shutdownErrs...)
	r.shutdownErrs = nil
	r.mu.Unlock()

	if err := r.secrets.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// stopOwnedSupervisor 取消并等待自建监督器退出，再无限期等待所有 Bot Serve 返回。
func (r *Runtime) stopOwnedSupervisor(supCancel context.CancelFunc, supDone <-chan error) error {
	supCancel()
	var supErr error
	if supDone != nil {
		if err := <-supDone; err != nil && !errors.Is(err, context.Canceled) {
			supErr = err
		}
	}
	warnAfter := botStopTimeout + 5*time.Second
	if report, _ := r.sup.UnstoppedServiceReport(); len(report) > 0 {
		warnAfter = 0
	}
	r.WaitBotsStopped(warnAfter)
	return supErr
}

// Config 返回已解析的服务端启动配置。
func (r *Runtime) Config() *config.Config { return r.cfg }

// Secrets 返回已打开的加密 SQLite 密钥库服务。
func (r *Runtime) Secrets() *secret.Service { return r.secrets }

// ensureOwnedSupStarted 幂等地拉起 [Runtime] 自建的 suture 监督器。
func (r *Runtime) ensureOwnedSupStarted(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("botruntime: runtime is closed")
	}
	if !r.ownsSup || r.supStarted {
		return nil
	}
	supCtx, cancel := context.WithCancel(ctx)
	r.supCancel = cancel
	r.supDone = r.sup.ServeBackground(supCtx)
	r.supStarted = true
	return nil
}

// recordShutdownErr 记录停机或解锁阶段产生的真实错误，供 [Runtime.Close] 汇总返回。
func (r *Runtime) recordShutdownErr(err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	r.shutdownErrs = append(r.shutdownErrs, err)
	r.mu.Unlock()
}

// activeServeSnapshot 返回当前活跃排空通道与排序去重后的未退出 Bot ID 列表。
func (r *Runtime) activeServeSnapshot() (<-chan struct{}, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.activeServes) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(r.activeServes))
	ids := make([]string, 0, len(r.activeServes))
	for _, id := range r.activeServes {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return r.activeDrainCh, ids
}

// logPendingBotStop 在超时后记录一条仍在退出的 Bot 警告日志。
func (r *Runtime) logPendingBotStop(ids []string) {
	if len(ids) == 0 {
		return
	}
	r.logger.Warn("botruntime: waiting for bots to exit after stop timeout", "bots", ids)
}

// WaitBotsStopped 无限期等待所有已启动的 [botService.Serve] 调用返回（含文件锁释放）。
//
// 参数 warnAfter：
//   - <= 0：若仍有未退出 Bot，立即记录一条警告日志并继续无限期等待。
//   - > 0：超过该时长仍未全部退出时，仅记录一条警告日志列出未退出 Bot，然后继续无限期等待。
func (r *Runtime) WaitBotsStopped(warnAfter time.Duration) {
	warned := false
	var timer *time.Timer
	var timeoutC <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	if warnAfter > 0 {
		timer = time.NewTimer(warnAfter)
		timeoutC = timer.C
	}
	for {
		ch, ids := r.activeServeSnapshot()
		if ch == nil {
			return
		}
		if warnAfter <= 0 && !warned {
			r.logPendingBotStop(ids)
			warned = true
		}
		select {
		case <-ch:
		case <-timeoutC:
			_, pending := r.activeServeSnapshot()
			r.logPendingBotStop(pending)
			warned = true
			timeoutC = nil
		}
	}
}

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
