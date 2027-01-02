package botruntime

import (
	"sort"
	"time"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// ListBots 返回数据库中的全部 Bot，并合并运行状态或启动失败原因。
//
// 未运行且没有失败记录的 Bot 显示为 stopped。启动或加载失败的 Bot 显示为 failed，
// LastError 为记录的原因，可供 Ops /v1/ops/status 与 /v1/ops/bots 查询。
func (r *Runtime) ListBots() []opsapi.BotInfo {
	r.mu.Lock()
	live := make(map[string]time.Time, len(r.running))
	for id, startedAt := range r.running {
		live[id] = startedAt
	}
	botList := make([]config.BotConfig, 0, len(r.botCfgs))
	for _, bc := range r.botCfgs {
		botList = append(botList, bc)
	}
	loadErrors := make(map[string]string, len(r.loadErrors))
	for id, reason := range r.loadErrors {
		loadErrors[id] = reason
	}
	failedMap := make(map[string]string, len(r.failed))
	for id, reason := range r.failed {
		failedMap[id] = reason
	}
	r.mu.Unlock()

	sort.Slice(botList, func(i, j int) bool { return botList[i].ID < botList[j].ID })
	out := make([]opsapi.BotInfo, 0, len(botList)+len(loadErrors))
	seen := make(map[string]struct{}, len(botList))
	for _, bc := range botList {
		seen[bc.ID] = struct{}{}
		info := opsapi.BotInfo{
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
	var errIDs []string
	for id := range loadErrors {
		if _, ok := seen[id]; !ok {
			errIDs = append(errIDs, id)
		}
	}
	sort.Strings(errIDs)
	for _, id := range errIDs {
		out = append(out, opsapi.BotInfo{ID: id, State: botStateFailed, LastError: loadErrors[id]})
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

// clearBotFailure 在 Bot 成功启动或保存为 stopped 后去掉失败记录。
func (r *Runtime) clearBotFailure(id string) {
	r.mu.Lock()
	delete(r.failed, id)
	r.mu.Unlock()
}
