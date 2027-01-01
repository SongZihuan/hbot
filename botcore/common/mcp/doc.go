// Package mcp 定义 botcore MCP 端点工具集、事件源、游标读取契约接口以及 MCP 自身的数据类型与错误。
//
// 本包仅依赖 Go 标准库，不导入 common/llm、common/store、适配器或核心引擎。
// 工具说明、调用与结果使用本包自有类型（[ToolSpec]、[ToolCall]、[ToolResult]），
// 由使用方在与 common/llm 交互时做字段转换。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - mcp.go：[Toolset]、[EventSource]、[EventSourceFunc]、[ObservationSink] 与 [CursorReader]
//   - tools.go：[ToolSpec]、[ToolCall] 与 [ToolResult]
//   - observation.go：[Observation]
//   - errors.go：MCP 契约哨兵错误
package mcp
