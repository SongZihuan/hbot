package botruntime

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// GetBot 返回当前生效的 Bot 定义。定义里仅保留 `${secret.名称}` 引用原文，不含密钥值。
func (r *Runtime) GetBot(id string) (config.BotConfig, error) {
	return r.lookupBotConfig(id)
}

// PushBot 校验 Bot 定义与所有 `${secret.名称}` 引用后写入 `state.db`；若该 Bot 正在运行则热重启它。
//
// 校验失败、存在非法位置的 `${secret.`、包含已删除旧字段（如 `secret_scope`/`auth_header`）
// 或所引用密钥缺失时直接报错，不写入数据库也不中断正在运行的 Bot。
// 若该 Bot 此前未运行，保存后保持 stopped，等待显式 `bot start`。
func (r *Runtime) PushBot(id string, raw []byte) error {
	bc, err := config.ParseBotYAML(raw, id)
	if err != nil {
		return err
	}
	refs, err := config.ExtractSecretRefs(bc)
	if err != nil {
		return err
	}
	if missing := missingSecrets(r.secrets, bc.ID, refs); len(missing) > 0 {
		return fmt.Errorf("botruntime: bot %q missing referenced secrets: %s", bc.ID, strings.Join(missing, ", "))
	}

	unlock := r.lockBotOp(bc.ID)
	defer unlock()
	wasRunning := r.isBotRunning(bc.ID)
	if wasRunning {
		if stopErr := r.stopActiveBot(bc.ID); stopErr != nil {
			r.logger.Warn("botruntime: bot stop before push rebuild returned error", "bot_id", bc.ID, "err", stopErr)
		}
	}
	if err := saveBotDefinition(r.cfg.HomeDir, bc); err != nil {
		if wasRunning {
			r.recordBotFailure(bc.ID, err)
		}
		return err
	}
	r.upsertBotConfig(bc)
	if !wasRunning {
		r.clearBotFailure(bc.ID)
		return nil
	}
	return r.startBotLocked(bc)
}

// DeleteBot 停止指定 Bot 并删除其 `state.db` 中的定义行，保留运行时状态与记忆。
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
	if err := deleteBotDefinition(r.cfg.HomeDir, id); err != nil {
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

// botConfigured 报告 Bot 是否仍在内存定义、加载失败记录或 `state.db` 中。
func (r *Runtime) botConfigured(id string) bool {
	if _, err := r.lookupBotConfig(id); err == nil {
		return true
	}
	r.mu.Lock()
	_, failedLoad := r.loadErrors[id]
	r.mu.Unlock()
	if failedLoad {
		return true
	}
	return hasBotDefinition(r.cfg.HomeDir, id)
}

// upsertBotConfig 把校验通过的定义写入内存，供后续启停与 get 使用。
func (r *Runtime) upsertBotConfig(bc config.BotConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.botCfgs[bc.ID] = bc
	delete(r.loadErrors, bc.ID)
}

// removeBotConfig 从内存配置中去掉指定 Bot，不影响其他 Bot。
func (r *Runtime) removeBotConfig(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.botCfgs, id)
	delete(r.loadErrors, id)
}
