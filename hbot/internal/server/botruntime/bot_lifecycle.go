package botruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/gofrs/flock"
	"github.com/thejerf/suture/v4"
)

const (
	// botStateFailed 是单个 Bot 初始化或启动失败后对外暴露的状态。
	botStateFailed = "failed"
	// botStopTimeout 是移除单个 Bot 服务时等待其退出的最长时长。
	botStopTimeout = 15 * time.Second
)

// permanentBotError 标记不可通过自动重启恢复的配置、密钥或锁错误。
type permanentBotError struct {
	// err 是原始错误原因。
	err error
}

// Error 返回原始错误信息。
func (e permanentBotError) Error() string { return e.err.Error() }

// Unwrap 返回被包装的原始错误。
func (e permanentBotError) Unwrap() error { return e.err }

// botEntry 保存已注册到 suture 监督器中的单个 Bot 服务及其令牌。
type botEntry struct {
	// token 是 suture.Supervisor.Add 返回的服务令牌，用于精确移除。
	token suture.ServiceToken
	// svc 是对应的受托管服务实例。
	svc *botService
}

// botService 将单个 Bot 的加锁、装配与阻塞式 botcore.Instance.Serve 适配为 suture.Service。
type botService struct {
	// rt 是所属运行时管理器。
	rt *Runtime
	// id 是 Bot 标识符。
	id string
	// cfg 是加入监督器时的快照配置，实际运行前会优先读取最新定义。
	cfg config.BotConfig
	// everReady 标记该服务实例是否曾成功到达 Ready 状态。
	everReady atomic.Bool
	// firstOnce 确保首次启动结果通道只写入一次。
	firstOnce sync.Once
	// firstResult 向等待首次启动结果的 StartBot/RestartBot 回传 nil 或错误。
	firstResult chan error
}

// String 返回该 Bot 在 suture 事件日志中的标识名。
func (s *botService) String() string { return "bot:" + s.id }

// notifyFirst 幂等地向首次启动等待者回传结果。
func (s *botService) notifyFirst(err error) {
	s.firstOnce.Do(func() {
		s.firstResult <- err
	})
}

// failPermanent 记录永久性失败并清理监督器条目，返回 [suture.ErrDoNotRestart] 避免无限重启刷日志。
func (s *botService) failPermanent(err error) error {
	s.rt.clearBotEntry(s.id, s)
	s.rt.recordBotFailure(s.id, err)
	s.notifyFirst(err)
	return fmt.Errorf("%w: %w", suture.ErrDoNotRestart, err)
}

// failRetryable 记录运行期失败并摘除活跃标记，把错误原样交由 suture 按退避策略重启。
func (s *botService) failRetryable(err error) error {
	s.rt.markBotNotRunning(s.id, s)
	s.rt.recordBotFailure(s.id, err)
	s.notifyFirst(err)
	return err
}

// Serve 持有单实例文件锁并运行单个 Bot，直至 ctx 取消或遇到错误。
//
// 首次到达 Ready 之前的错误或永久性装配/锁错误返回 [suture.ErrDoNotRestart] 并保持 failed 状态；
// 运行期错误或子协程内捕获的 panic 交由 suture 按退避策略自动重启。
func (s *botService) Serve(ctx context.Context) error {
	// 最先注册注销 defer，保证其在外层 recover 与 lk.Unlock 之后才标记本次 Serve 生命周期结束。
	leaveServe := s.rt.enterBotServe(s.id)
	defer leaveServe()

	defer func() {
		if rec := recover(); rec != nil {
			s.rt.markBotNotRunning(s.id, s)
			err := fmt.Errorf("botruntime: bot %q panicked: %v", s.id, rec)
			s.rt.recordBotFailure(s.id, err)
			s.notifyFirst(err)
			panic(rec)
		}
	}()

	if err := ctx.Err(); err != nil {
		s.notifyFirst(err)
		return err
	}

	lk, err := acquireBotLock(s.id, s.rt.cfg.BotDir(s.id))
	if err != nil {
		if ctx.Err() != nil {
			s.notifyFirst(ctx.Err())
			return ctx.Err()
		}
		return s.failPermanent(err)
	}
	defer func() {
		if uerr := lk.Unlock(); uerr != nil && ctx.Err() != nil {
			s.rt.recordShutdownErr(fmt.Errorf("botruntime: unlock bot %q: %w", s.id, uerr))
		}
	}()

	bc, err := s.rt.lookupBotConfig(s.id)
	if err != nil {
		bc = s.cfg
	}
	onReady := func() {
		s.everReady.Store(true)
		s.rt.markBotRunning(s.id, s)
		s.notifyFirst(nil)
	}
	err = s.rt.runBotOnce(ctx, bc, onReady)
	s.rt.markBotNotRunning(s.id, s)

	if ctx.Err() != nil {
		s.notifyFirst(ctx.Err())
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.rt.recordShutdownErr(fmt.Errorf("botruntime: stop bot %q: %w", s.id, err))
		}
		return ctx.Err()
	}
	if err == nil {
		err = fmt.Errorf("botruntime: bot %q exited unexpectedly", s.id)
	}
	var perm permanentBotError
	if !s.everReady.Load() || errors.As(err, &perm) {
		return s.failPermanent(err)
	}
	return s.failRetryable(err)
}

// runBotOnce 执行一次 Bot 实例装配与阻塞运行，支持测试钩子覆写。
func (r *Runtime) runBotOnce(ctx context.Context, bc config.BotConfig, onReady func()) error {
	if r.serveBot != nil {
		return r.serveBot(ctx, bc, onReady)
	}
	return r.serveBotInstance(ctx, bc, onReady)
}

// enterBotServe 登记一次 [botService.Serve] 执行，返回幂等的注销函数。
//
// 必须在 acquireBotLock 之前调用并最先 defer，确保注销晚于单实例文件锁释放。
func (r *Runtime) enterBotServe(botID string) func() {
	r.mu.Lock()
	r.activeSeq++
	seq := r.activeSeq
	if r.activeServes == nil {
		r.activeServes = make(map[uint64]string)
	}
	if len(r.activeServes) == 0 {
		r.activeDrainCh = make(chan struct{})
	}
	r.activeServes[seq] = botID
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.activeServes, seq)
			if len(r.activeServes) == 0 && r.activeDrainCh != nil {
				close(r.activeDrainCh)
				r.activeDrainCh = nil
			}
			r.mu.Unlock()
		})
	}
}

// acquireBotLock 为指定 Bot 创建目录并获取 `<dataDir>/.lock` 单实例文件锁。
func acquireBotLock(id, dataDir string) (*flock.Flock, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("botruntime: create bot dir: %w", err)
	}
	lk := flock.New(filepath.Join(dataDir, ".lock"))
	locked, err := lk.TryLock()
	if err != nil {
		return nil, fmt.Errorf("botruntime: acquire lock for %q: %w", id, err)
	}
	if !locked {
		return nil, fmt.Errorf("botruntime: bot %q is already running (lock held)", id)
	}
	return lk, nil
}

// addBotEntry 构造新的 [botService] 并向 suture 监督器注册。
func (r *Runtime) addBotEntry(bc config.BotConfig) (*botService, error) {
	svc := &botService{
		rt:          r,
		id:          bc.ID,
		cfg:         bc,
		firstResult: make(chan error, 1),
	}
	entry := &botEntry{svc: svc}
	r.mu.Lock()
	r.entries[bc.ID] = entry
	r.mu.Unlock()

	token := r.sup.Add(svc)
	if token == (suture.ServiceToken{}) {
		r.clearBotEntry(bc.ID, svc)
		return nil, fmt.Errorf("botruntime: supervisor is not running")
	}
	r.mu.Lock()
	if r.entries[bc.ID] == entry {
		entry.token = token
	}
	r.mu.Unlock()
	return svc, nil
}

// stopActiveBot 从条目表摘除指定 Bot，并通过 suture 同步移除并等待其退出。
func (r *Runtime) stopActiveBot(id string) error {
	r.mu.Lock()
	entry := r.entries[id]
	delete(r.entries, id)
	delete(r.running, id)
	r.mu.Unlock()
	if entry == nil || entry.token == (suture.ServiceToken{}) {
		return nil
	}
	err := r.sup.RemoveAndWait(entry.token, botStopTimeout)
	if errors.Is(err, suture.ErrSupervisorNotRunning) || errors.Is(err, suture.ErrSupervisorNotStarted) {
		return nil
	}
	return err
}

// StartBot 记录期望状态为运行，并将单个已配置 Bot 加入 suture 监督器等待首次启动结果。
//
// 初始化或启动失败时把该 Bot 标为 failed 并返回错误，不影响其他 Bot。
func (r *Runtime) StartBot(id string) error {
	unlock := r.lockBotOp(id)
	defer unlock()
	bc, err := r.lookupBotConfig(id)
	if err != nil {
		return err
	}
	if err := setBotDesiredState(r.cfg.HomeDir, bc.ID, desiredStateRunning); err != nil {
		return err
	}
	r.setDesiredState(bc.ID, desiredStateRunning)
	return r.startBotLocked(bc)
}

// startBotLocked 在已持有该 Bot 操作锁时启动单个 Bot 并等待首次就绪或失败。
func (r *Runtime) startBotLocked(bc config.BotConfig) error {
	if r.isBotRunning(bc.ID) {
		return nil
	}
	if r.isClosed() {
		return fmt.Errorf("botruntime: runtime is closed")
	}
	if r.ownsSup {
		if err := r.ensureOwnedSupStarted(context.Background()); err != nil {
			return err
		}
	}
	_ = r.stopActiveBot(bc.ID)

	svc, err := r.addBotEntry(bc)
	if err != nil {
		r.recordBotFailure(bc.ID, err)
		return err
	}
	select {
	case err := <-svc.firstResult:
		return err
	case <-r.closedCh:
		return fmt.Errorf("botruntime: runtime is closed")
	}
}

// StopBot 记录期望状态为停止并从 suture 监督器移除单个 Bot 实例，不影响其他 Bot。
func (r *Runtime) StopBot(id string) error {
	unlock := r.lockBotOp(id)
	defer unlock()
	if _, err := r.lookupBotConfig(id); err != nil {
		return err
	}
	if err := setBotDesiredState(r.cfg.HomeDir, id, desiredStateStopped); err != nil {
		return err
	}
	r.setDesiredState(id, desiredStateStopped)
	err := r.stopActiveBot(id)
	r.clearBotFailure(id)
	return err
}

// RestartBot 从 suture 移除指定 Bot，按当前配置和最新密钥新建服务并重新加入，同时记录期望状态为运行。
//
// 不影响服务端、Ops 控制面或其他 Bot。
func (r *Runtime) RestartBot(id string) error {
	unlock := r.lockBotOp(id)
	defer unlock()
	bc, err := r.lookupBotConfig(id)
	if err != nil {
		return err
	}
	if err := setBotDesiredState(r.cfg.HomeDir, bc.ID, desiredStateRunning); err != nil {
		return err
	}
	r.setDesiredState(bc.ID, desiredStateRunning)
	if stopErr := r.stopActiveBot(id); stopErr != nil {
		r.logger.Warn("botruntime: bot stop before rebuild returned error", "bot_id", id, "err", stopErr)
	}
	return r.startBotLocked(bc)
}

// markBotRunning 在 svc 仍是当前条目时将 Bot 标为 running 并清除失败原因。
func (r *Runtime) markBotRunning(id string, svc *botService) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entries[id]; entry == nil || entry.svc != svc {
		return
	}
	r.running[id] = time.Now().UTC()
	delete(r.failed, id)
}

// markBotNotRunning 在 svc 仍是当前条目时移除 running 标记。
func (r *Runtime) markBotNotRunning(id string, svc *botService) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entries[id]; entry == nil || entry.svc != svc {
		return
	}
	delete(r.running, id)
}

// clearBotEntry 在 svc 仍是当前条目时移除其监督器条目与 running 标记。
func (r *Runtime) clearBotEntry(id string, svc *botService) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entries[id]; entry != nil && entry.svc == svc {
		delete(r.entries, id)
		delete(r.running, id)
	}
}

// isBotRunning 报告指定 Bot 当前是否处于 Ready 运行态。
func (r *Runtime) isBotRunning(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.running[id]
	return ok
}

// isBotManaged 报告指定 Bot 当前是否已加入 suture 监督器或处于 running 态。
func (r *Runtime) isBotManaged(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.running[id]; ok {
		return true
	}
	_, ok := r.entries[id]
	return ok
}

// isClosed 报告运行时是否已进入关闭状态。
func (r *Runtime) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// ListIDs 返回当前正在运行的 Bot ID 列表（按字典序排序）。
func (r *Runtime) ListIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.running))
	for id := range r.running {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
