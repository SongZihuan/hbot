package engine

import (
	"context"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

// Toolset 是供主循环同步调用的工具集合端口。
//
// 幂等约定：不允许转后台（后台超时为 0）且具有副作用的工具，实现方必须自行保证幂等（例如使用去重 ID）；
// 前台超时或突发思考触发取消时，引擎只发送取消信号、不等待协程退出，并在工具结果中标注「副作用不确定」。
type Toolset interface {
	ListTools() []llmcontract.ToolSpec
	Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error)
}
