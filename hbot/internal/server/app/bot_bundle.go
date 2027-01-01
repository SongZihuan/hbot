package app

import (
	"io"

	"github.com/SongZihuan/hbot/hbot/internal/server/bots"
)

// ExportBotBundle streams a bot's light state bundle to w. If the bot is running,
// it is stopped briefly for SQLite consistency and restarted afterwards.
func (a *App) ExportBotBundle(botID string, w io.Writer) error {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return err
	}
	unlock := a.lockBotOp(botID)
	defer unlock()
	wasRunning := a.mgr.IsRunning(botID)
	if wasRunning {
		if err := a.mgr.Stop(botID); err != nil {
			return err
		}
	}
	exportErr := bots.ExportBundleToWriter(a.cfg.BotDir(botID), w)
	if wasRunning {
		return a.restartAfterBundleLocked(botID, exportErr)
	}
	return exportErr
}

// ImportBotBundle extracts a streamed light state bundle into botID's directory.
// If the bot is running, it is stopped during extraction and restarted afterwards.
func (a *App) ImportBotBundle(botID string, r io.Reader) error {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return err
	}
	unlock := a.lockBotOp(botID)
	defer unlock()
	wasRunning := a.mgr.IsRunning(botID)
	if wasRunning {
		if err := a.mgr.Stop(botID); err != nil {
			return err
		}
	}
	importErr := bots.ImportBundleFromReader(r, a.cfg.BotDir(botID))
	if wasRunning {
		return a.restartAfterBundleLocked(botID, importErr)
	}
	return importErr
}

// restartAfterBundleLocked 在已持有该 Bot 操作锁时，于状态包操作后重新启动 Bot。
//
// prev 是导出或导入本身的错误；重启失败时仅在 prev 为空时返回重启错误。
func (a *App) restartAfterBundleLocked(botID string, prev error) error {
	bc, err := a.lookupBotConfig(botID)
	if err != nil {
		if prev == nil {
			return err
		}
		return prev
	}
	if restartErr := a.startBotLocked(bc); restartErr != nil && prev == nil {
		return restartErr
	}
	return prev
}
