package botruntime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/gofrs/flock"
)

// botStateFailed 是单个 Bot 初始化或启动失败后对外暴露的状态。
const botStateFailed = "failed"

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

// launchBot 装配、加锁并直接启动单个已配置 Bot。成功时清除该 Bot 的失败记录。
func (r *Runtime) launchBot(ctx context.Context, bc config.BotConfig) error {
	inst, err := r.buildBotInstance(bc)
	if err != nil {
		return err
	}
	lk, err := acquireBotLock(bc.ID, r.cfg.BotDir(bc.ID))
	if err != nil {
		_ = inst.Close()
		return err
	}
	if err := inst.Start(ctx); err != nil {
		_ = inst.Close()
		_ = lk.Unlock()
		return fmt.Errorf("botruntime: start bot %q: %w", bc.ID, err)
	}
	r.mu.Lock()
	r.active[bc.ID] = &activeBot{
		id:        bc.ID,
		instance:  inst,
		lock:      lk,
		startedAt: time.Now().UTC(),
	}
	delete(r.failed, bc.ID)
	r.mu.Unlock()
	return nil
}

// stopActiveBot 从活跃表中移除指定 Bot 并关闭其运行实例与文件锁。
func (r *Runtime) stopActiveBot(id string) error {
	r.mu.Lock()
	b, ok := r.active[id]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	delete(r.active, id)
	r.mu.Unlock()
	return closeActiveBot(b)
}

// closeActiveBot 关闭单个 Bot 的 botcore 实例并释放其 `.lock` 文件锁。
func closeActiveBot(b *activeBot) error {
	var firstErr error
	if b.instance != nil {
		if err := b.instance.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if b.lock != nil {
		if err := b.lock.Unlock(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// closeAllBots 并发关闭全部活跃 Bot 实例并等待退出，返回遇到的第一个错误。
func (r *Runtime) closeAllBots() error {
	r.mu.Lock()
	bots := make([]*activeBot, 0, len(r.active))
	for _, b := range r.active {
		bots = append(bots, b)
	}
	r.active = make(map[string]*activeBot)
	r.mu.Unlock()

	errs := make(chan error, len(bots))
	var wg sync.WaitGroup
	for _, b := range bots {
		wg.Add(1)
		go func(bot *activeBot) {
			defer wg.Done()
			if err := closeActiveBot(bot); err != nil {
				errs <- err
			}
		}(b)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// StartBot 记录期望状态为运行，并用最新密钥装配和启动单个已配置 Bot。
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

// startBotLocked 在已持有该 Bot 操作锁时启动单个 Bot。
func (r *Runtime) startBotLocked(bc config.BotConfig) error {
	if r.isBotRunning(bc.ID) {
		return nil
	}
	r.mu.Lock()
	runCtx := r.runCtx
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return fmt.Errorf("botruntime: runtime is closed")
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	_ = r.stopActiveBot(bc.ID)

	if err := r.launchBot(runCtx, bc); err != nil {
		if r.isBotRunning(bc.ID) {
			r.clearBotFailure(bc.ID)
			return nil
		}
		r.recordBotFailure(bc.ID, err)
		return err
	}
	return nil
}

// StopBot 记录期望状态为停止并停止单个 Bot 实例，不影响同宿主下的其他 Bot。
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
	return r.stopActiveBot(id)
}

// RestartBot 停止指定 Bot，按当前配置和最新密钥重建并启动，同时记录期望状态为运行。
//
// 不影响服务端、Ops 控制面或其他 Bot。停止阶段的错误会记日志；重建失败时
// 由 [Runtime.startBotLocked] 把该 Bot 标为 failed 并返回原因。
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

// isBotRunning 报告指定 Bot 当前是否处于活跃运行映射中。
func (r *Runtime) isBotRunning(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.active[id]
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
	out := make([]string, 0, len(r.active))
	for id := range r.active {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
