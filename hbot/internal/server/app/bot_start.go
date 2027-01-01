package app

import (
	"context"
	"fmt"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// botStateFailed 是单个 Bot 初始化或启动失败后对外暴露的状态。
const botStateFailed = "failed"

// Start 逐个初始化并启动配置中的 Bot。
//
// 单个 Bot 失败时只标记该 Bot 为 failed 并记录原因，Start 仍返回 nil，
// 以便 Server 与 Ops 继续运行。bots 为空时直接成功。
func (a *App) Start(ctx context.Context) error {
	a.mu.Lock()
	if a.started || a.stopped {
		a.mu.Unlock()
		return fmt.Errorf("app: already started or stopped")
	}
	a.started = true
	a.runCtx = ctx
	bots := append([]config.BotConfig(nil), a.cfg.Bots...)
	a.mu.Unlock()

	for _, bc := range bots {
		unlock := a.lockBotOp(bc.ID)
		current, err := a.lookupBotConfig(bc.ID)
		if err != nil {
			unlock()
			continue
		}
		err = a.launchBot(ctx, current)
		if err != nil && a.mgr.IsRunning(current.ID) {
			// 并发的 StartBot 可能已经把该 Bot 拉起；不要覆盖成 failed。
			a.clearBotFailure(current.ID)
		} else if err != nil {
			a.recordBotFailure(current.ID, err)
		}
		unlock()
	}
	return nil
}

// launchBot 装配、注册并启动单个已配置 Bot。成功时清除该 Bot 的失败记录。
func (a *App) launchBot(ctx context.Context, bc config.BotConfig) error {
	inst, err := a.buildBotInstance(bc)
	if err != nil {
		return err
	}
	if err := a.mgr.Register(bc.ID, a.cfg.BotDir(bc.ID), inst); err != nil {
		_ = inst.Close()
		return err
	}
	if err := a.mgr.Start(ctx, bc.ID); err != nil {
		_ = a.mgr.Stop(bc.ID)
		return err
	}
	a.clearBotFailure(bc.ID)
	return nil
}

// StartBot 用最新密钥装配并启动单个已配置 Bot。
//
// 初始化或启动失败时把该 Bot 标为 failed 并返回错误，不影响其他 Bot。
func (a *App) StartBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	bc, err := a.lookupBotConfig(id)
	if err != nil {
		return err
	}
	return a.startBotLocked(bc)
}

// startBotLocked 在已持有该 Bot 操作锁时启动单个 Bot。
func (a *App) startBotLocked(bc config.BotConfig) error {
	if a.mgr.IsRunning(bc.ID) {
		return nil
	}
	a.mu.Lock()
	runCtx := a.runCtx
	stopped := a.stopped
	a.mu.Unlock()
	if stopped {
		return fmt.Errorf("app: server is stopping")
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	_ = a.mgr.Stop(bc.ID)

	if err := a.launchBot(runCtx, bc); err != nil {
		if a.mgr.IsRunning(bc.ID) {
			a.clearBotFailure(bc.ID)
			return nil
		}
		a.recordBotFailure(bc.ID, err)
		return err
	}
	return nil
}

// StopBot stops a single bot instance without affecting sibling bots.
func (a *App) StopBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	if _, err := a.lookupBotConfig(id); err != nil {
		return err
	}
	return a.mgr.Stop(id)
}

// RestartBot 停止指定 Bot，按当前配置和最新密钥重建并启动。
//
// 不影响 Server、Ops 或其他 Bot。停止阶段的错误会记日志；重建失败时
// 由 [App.startBotLocked] 把该 Bot 标为 failed 并返回原因。
func (a *App) RestartBot(id string) error {
	unlock := a.lockBotOp(id)
	defer unlock()
	bc, err := a.lookupBotConfig(id)
	if err != nil {
		return err
	}
	if stopErr := a.mgr.Stop(id); stopErr != nil {
		a.logger.Warn("app: bot stop before rebuild returned error", "bot_id", id, "err", stopErr)
	}
	return a.startBotLocked(bc)
}
