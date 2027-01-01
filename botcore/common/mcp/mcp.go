package mcp

import "context"

// Toolset 是 MCP 端点提供的工具发现与执行契约接口。
type Toolset interface {
	ListTools() []ToolSpec
	Call(ctx context.Context, call ToolCall) (ToolResult, error)
}

// ObservationSink 是后台事件源把外部观察写入上层队列的投递口。
//
// 返回值：
//   - true：调用方可继续运行。
//   - false：ctx 已取消，事件源应尽快退出。
type ObservationSink func(ctx context.Context, obs Observation) bool

// EventSource 是后台持续采集外部信号的被动事件源契约接口。
type EventSource interface {
	Run(ctx context.Context, emit ObservationSink) error
}

// EventSourceFunc 把普通函数适配为 [EventSource]。
type EventSourceFunc func(ctx context.Context, emit ObservationSink) error

// Run 调用 f 完成事件采集。
func (f EventSourceFunc) Run(ctx context.Context, emit ObservationSink) error {
	return f(ctx, emit)
}

// CursorReader 读取某端点事件流上次保存的游标，供 MCP 事件轮询恢复。
type CursorReader interface {
	GetEventCursor(ctx context.Context, endpointID, eventName string) (string, error)
}
