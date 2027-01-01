package botruntime

import (
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// ListBots 返回配置中的 Bot，并合并运行状态或启动失败原因。
//
// 未注册且没有失败记录的 Bot 显示为 stopped。启动失败的 Bot 显示为 failed，
// LastError 为记录的原因，可供 Ops /v1/ops/status 与 /v1/ops/bots 查询。
func (r *Runtime) ListBots() []opsproto.BotInfo {
	r.mu.Lock()
	live := make(map[string]time.Time, len(r.active))
	for id, b := range r.active {
		live[id] = b.startedAt
	}
	botList := append([]config.BotConfig(nil), r.cfg.Bots...)
	botErrors := make(map[string]string, len(r.cfg.BotErrors))
	for id, reason := range r.cfg.BotErrors {
		botErrors[id] = reason
	}
	failedMap := make(map[string]string, len(r.failed))
	for id, reason := range r.failed {
		failedMap[id] = reason
	}
	r.mu.Unlock()

	out := make([]opsproto.BotInfo, 0, len(botList)+len(botErrors))
	seen := make(map[string]struct{}, len(botList))
	for _, bc := range botList {
		seen[bc.ID] = struct{}{}
		info := opsproto.BotInfo{
			ID:       bc.ID,
			Provider: bc.LLM.Provider,
			Model:    bc.LLM.Model,
			State:    "stopped",
		}
		if startedAt, ok := live[bc.ID]; ok {
			info.State = "running"
			info.StartedAt = startedAt
		} else if reason, failed := failedMap[bc.ID]; failed {
			info.State = botStateFailed
			info.LastError = reason
		}
		out = append(out, info)
	}
	for id, reason := range botErrors {
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, opsproto.BotInfo{ID: id, State: botStateFailed, LastError: reason})
	}
	return out
}

// recordBotFailure 把单个 Bot 标为 failed，写入日志，并保留原因供 [Runtime.ListBots] 查询。
func (r *Runtime) recordBotFailure(id string, err error) {
	reason := err.Error()
	r.mu.Lock()
	if r.failed == nil {
		r.failed = make(map[string]string)
	}
	r.failed[id] = reason
	r.mu.Unlock()
	r.logger.Error("botruntime: bot failed", "bot_id", id, "err", reason)
}

// clearBotFailure 在 Bot 成功启动后去掉失败记录。
func (r *Runtime) clearBotFailure(id string) {
	r.mu.Lock()
	delete(r.failed, id)
	r.mu.Unlock()
}
