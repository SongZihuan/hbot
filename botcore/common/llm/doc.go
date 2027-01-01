// Package llm 定义 botcore 模型推理契约接口、消息与工具值类型以及模型层错误。
//
// 本包仅依赖 Go 标准库，不导入任何其他契约包（common/mcp、common/store）、适配器或核心引擎。
// 工具定义、调用与结果类型（[ToolSpec]、[ToolCall]、[ToolResult]）统一定义在本包，
// 供模型适配器与内置工具集直接共用。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - llm.go：[Model]、[RunLogSink]、轮次上下文辅助与思考请求/响应类型
//   - message.go：[Role]、[Message]、[ToolSpec]、[ToolCall]、[ToolResult] 与 [ToolTimeoutPolicy]
//   - errors.go：模型契约哨兵错误
package llm
