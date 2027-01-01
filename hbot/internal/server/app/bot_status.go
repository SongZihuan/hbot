package app

import (
	"github.com/SongZihuan/hbot/hbot/internal/server/bots"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// ListBots 返回配置中的 Bot，并合并运行状态或启动失败原因。
//
// 未注册且没有失败记录的 Bot 显示为 stopped。启动失败的 Bot 显示为 failed，
// LastError 为记录的原因，可供 Ops /v1/ops/status 与 /v1/ops/bots 查询。
func (a *App) ListBots() []BotInfo {
	live := make(map[string]bots.BotStatus)
	for _, st := range a.mgr.Statuses() {
		live[st.ID] = st
	}
	a.mu.Lock()
	botList := append([]config.BotConfig(nil), a.cfg.Bots...)
	botErrors := make(map[string]string, len(a.cfg.BotErrors))
	for id, reason := range a.cfg.BotErrors {
		botErrors[id] = reason
	}
	a.mu.Unlock()

	out := make([]BotInfo, 0, len(botList)+len(botErrors))
	seen := make(map[string]struct{}, len(botList))
	for _, bc := range botList {
		seen[bc.ID] = struct{}{}
		info := BotInfo{
			ID:       bc.ID,
			Provider: bc.LLM.Provider,
			Model:    bc.LLM.Model,
			State:    "stopped",
		}
		if st, ok := live[bc.ID]; ok {
			info.State = st.State
			info.StartedAt = st.StartedAt
			info.LastError = st.LastError
		} else if reason, failed := a.botFailure(bc.ID); failed {
			info.State = botStateFailed
			info.LastError = reason
		}
		out = append(out, info)
	}
	for id, reason := range botErrors {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, BotInfo{ID: id, State: botStateFailed, LastError: reason})
	}
	return out
}

// recordBotFailure 把单个 Bot 标为 failed，写入日志，并保留原因供 [App.ListBots] 查询。
func (a *App) recordBotFailure(id string, err error) {
	reason := err.Error()
	a.mu.Lock()
	if a.failed == nil {
		a.failed = make(map[string]string)
	}
	a.failed[id] = reason
	a.mu.Unlock()
	a.logger.Error("app: bot failed", "bot_id", id, "err", reason)
}

// clearBotFailure 在 Bot 成功启动后去掉失败记录。
func (a *App) clearBotFailure(id string) {
	a.mu.Lock()
	delete(a.failed, id)
	a.mu.Unlock()
}

// botFailure 返回启动阶段记录的失败原因；没有记录时 ok 为 false。
func (a *App) botFailure(id string) (reason string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	reason, ok = a.failed[id]
	return reason, ok
}
