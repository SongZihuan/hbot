package botruntime

import (
	"fmt"
	"os"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// GetBot 返回当前生效的 Bot 定义。定义里只有密钥 scope 名，不含密钥值。
func (r *Runtime) GetBot(id string) (config.BotConfig, error) {
	return r.lookupBotConfig(id)
}

// PushBot 校验并原子写入 bot.d/<bot_id>.yaml，然后只热重启该 Bot。
//
// 校验失败时不落盘。重建失败时定义已保存，该 Bot 标为 failed。
func (r *Runtime) PushBot(id string, raw []byte) error {
	bc, err := config.ParseBotYAML(raw, id)
	if err != nil {
		return err
	}
	unlock := r.lockBotOp(bc.ID)
	defer unlock()
	if err := config.WriteBotConfig(r.cfg.HomeDir, bc); err != nil {
		return err
	}
	r.upsertBotConfig(bc)
	if stopErr := r.stopActiveBot(bc.ID); stopErr != nil {
		r.logger.Warn("botruntime: bot stop before push rebuild returned error", "bot_id", bc.ID, "err", stopErr)
	}
	return r.startBotLocked(bc)
}

// DeleteBot 停止指定 Bot 并删除 bot.d 中的定义，保留 bots/<bot_id>/ 运行时状态。
func (r *Runtime) DeleteBot(id string) error {
	if err := config.ValidateBotID(id); err != nil {
		return err
	}
	unlock := r.lockBotOp(id)
	defer unlock()
	if !r.botConfigured(id) {
		return fmt.Errorf("botruntime: unknown bot %q", id)
	}
	if err := r.stopActiveBot(id); err != nil {
		r.logger.Warn("botruntime: bot stop before delete returned error", "bot_id", id, "err", err)
	}
	if err := config.DeleteBotConfigFile(r.cfg.HomeDir, id); err != nil {
		return err
	}
	r.removeBotConfig(id)
	r.clearBotFailure(id)
	return nil
}

// lookupBotConfig 按 id 查找已加载的 Bot 配置。
func (r *Runtime) lookupBotConfig(id string) (config.BotConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bc, ok := r.botCfgs[id]
	if !ok {
		return config.BotConfig{}, fmt.Errorf("botruntime: unknown bot %q", id)
	}
	return bc, nil
}

// botConfigured 报告 Bot 是否仍在内存定义、加载失败记录或 bot.d 文件中。
func (r *Runtime) botConfigured(id string) bool {
	if _, err := r.lookupBotConfig(id); err == nil {
		return true
	}
	r.mu.Lock()
	_, failedLoad := r.cfg.BotErrors[id]
	r.mu.Unlock()
	if failedLoad {
		return true
	}
	_, err := os.Stat(config.BotConfigPath(r.cfg.HomeDir, id))
	return err == nil
}

// upsertBotConfig 把校验通过的定义写入内存，供后续启停与 get 使用。
func (r *Runtime) upsertBotConfig(bc config.BotConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.botCfgs[bc.ID] = bc
	delete(r.cfg.BotErrors, bc.ID)
	for i := range r.cfg.Bots {
		if r.cfg.Bots[i].ID == bc.ID {
			r.cfg.Bots[i] = bc
			return
		}
	}
	r.cfg.Bots = append(r.cfg.Bots, bc)
}

// removeBotConfig 从内存配置中去掉指定 Bot，不影响其他 Bot。
func (r *Runtime) removeBotConfig(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.botCfgs, id)
	delete(r.cfg.BotErrors, id)
	out := r.cfg.Bots[:0]
	for _, bc := range r.cfg.Bots {
		if bc.ID != id {
			out = append(out, bc)
		}
	}
	r.cfg.Bots = out
}
