package botcore

import (
	"context"
	"encoding/json"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/cron"
)

// cronRunLogToolset 包装 [cron.Manager] 工具集，在 cron__schedule 成功后写入 cron_schedule 运行日志。
type cronRunLogToolset struct {
	// cron 是定时唤醒调度器。
	cron *cron.Manager
	// onScheduled 在 cron__schedule 成功后回调。
	onScheduled func(storecontract.CronEntry)
}

// ListTools 返回 cron 领域工具定义。
func (c *cronRunLogToolset) ListTools() []llmcontract.ToolSpec {
	return c.cron.ListTools()
}

// Call 转发 cron 工具调用并在 cron__schedule 成功时回调记录事件。
func (c *cronRunLogToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := c.cron.Call(ctx, call)
	if err == nil && !res.IsError && call.Name == cron.ToolSchedule && c.onScheduled != nil {
		var entry storecontract.CronEntry
		if json.Unmarshal([]byte(res.Content), &entry) == nil && entry.ID != "" {
			c.onScheduled(entry)
		}
	}
	return res, err
}
