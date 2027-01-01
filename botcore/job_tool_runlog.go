package botcore

import (
	"context"
	"encoding/json"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/job"
)

// jobRunLogToolset 包装 [job.Manager] 工具集，在 job__cancel 成功后写入 job_status 运行日志。
type jobRunLogToolset struct {
	// jobs 是后台任务管理器。
	jobs *job.Manager
	// onJobStatus 在 job__cancel 成功后回调。
	onJobStatus func(storecontract.Job)
}

// ListTools 返回 job 领域工具定义。
func (c *jobRunLogToolset) ListTools() []llmcontract.ToolSpec {
	return c.jobs.ListTools()
}

// Call 转发 job 工具调用并在 job__cancel 成功时回调记录事件。
func (c *jobRunLogToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	res, err := c.jobs.Call(ctx, call)
	if err == nil && !res.IsError && call.Name == job.ToolCancel && c.onJobStatus != nil {
		var j storecontract.Job
		if json.Unmarshal([]byte(res.Content), &j) == nil && j.ID != "" {
			c.onJobStatus(j)
		}
	}
	return res, err
}
