package app

import (
	"fmt"
	"os"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	yamlv3 "gopkg.in/yaml.v3"
)

// GetBot 返回当前生效的 Bot 定义。定义里只有密钥 scope 名，不含密钥值。
func (a *App) GetBot(id string) (config.BotConfig, error) {
	return a.lookupBotConfig(id)
}

// PushBot 校验并原子写入 bot.d/<bot_id>.yaml，然后只热重启该 Bot。
//
// 校验失败时不落盘。重建失败时定义已保存，该 Bot 标为 failed。
func (a *App) PushBot(id string, raw []byte) error {
	bc, err := config.ParseBotYAML(raw, id)
	if err != nil {
		return err
	}
	unlock := a.lockBotOp(bc.ID)
	defer unlock()
	if err := config.WriteBotConfig(a.cfg.HomeDir, bc); err != nil {
		return err
	}
	a.upsertBotConfig(bc)
	if stopErr := a.mgr.Stop(bc.ID); stopErr != nil {
		a.logger.Warn("app: bot stop before push rebuild returned error", "bot_id", bc.ID, "err", stopErr)
	}
	return a.startBotLocked(bc)
}

// DeleteBot 停止指定 Bot 并删除 bot.d 中的定义，保留 bots/<bot_id>/ 运行时状态。
func (a *App) DeleteBot(id string) error {
	if err := config.ValidateBotID(id); err != nil {
		return err
	}
	unlock := a.lockBotOp(id)
	defer unlock()
	if !a.botConfigured(id) {
		return fmt.Errorf("app: unknown bot %q", id)
	}
	if err := a.mgr.Stop(id); err != nil {
		a.logger.Warn("app: bot stop before delete returned error", "bot_id", id, "err", err)
	}
	if err := config.DeleteBotConfigFile(a.cfg.HomeDir, id); err != nil {
		return err
	}
	a.removeBotConfig(id)
	a.clearBotFailure(id)
	return nil
}

// lookupBotConfig 按 id 查找已加载的 Bot 配置。
func (a *App) lookupBotConfig(id string) (config.BotConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	bc, ok := a.botCfgs[id]
	if !ok {
		return config.BotConfig{}, fmt.Errorf("app: unknown bot %q", id)
	}
	return bc, nil
}

// botConfigured 报告 Bot 是否仍在内存定义、加载失败记录或 bot.d 文件中。
func (a *App) botConfigured(id string) bool {
	if _, err := a.lookupBotConfig(id); err == nil {
		return true
	}
	a.mu.Lock()
	_, failedLoad := a.cfg.BotErrors[id]
	a.mu.Unlock()
	if failedLoad {
		return true
	}
	_, err := os.Stat(config.BotConfigPath(a.cfg.HomeDir, id))
	return err == nil
}

// MarshalBotYAML 把 Bot 定义编码为 YAML，供 get 返回。
func MarshalBotYAML(bc config.BotConfig) ([]byte, error) {
	raw, err := yamlv3.Marshal(&bc)
	if err != nil {
		return nil, fmt.Errorf("app: marshal bot %q: %w", bc.ID, err)
	}
	return raw, nil
}

// upsertBotConfig 把校验通过的定义写入内存，供后续启停与 get 使用。
func (a *App) upsertBotConfig(bc config.BotConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.botCfgs[bc.ID] = bc
	delete(a.cfg.BotErrors, bc.ID)
	for i := range a.cfg.Bots {
		if a.cfg.Bots[i].ID == bc.ID {
			a.cfg.Bots[i] = bc
			return
		}
	}
	a.cfg.Bots = append(a.cfg.Bots, bc)
}

// removeBotConfig 从内存配置中去掉指定 Bot，不影响其他 Bot。
func (a *App) removeBotConfig(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.botCfgs, id)
	delete(a.cfg.BotErrors, id)
	out := a.cfg.Bots[:0]
	for _, bc := range a.cfg.Bots {
		if bc.ID != id {
			out = append(out, bc)
		}
	}
	a.cfg.Bots = out
}
