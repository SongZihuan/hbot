// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包采用经典六边形架构：核心域 [internal/engine] 仅依赖 Go 标准库，
// 三个外部适配器单向依赖 engine 导出的端口、值类型与哨兵错误，彼此零横向依赖：
//   - internal/engine：纯 Go 确定性 O/T/A 事件循环、收件箱、时间线、长期记忆、待办及共享端口/类型/错误。
//   - internal/store：轻状态包持久化（SQLite WAL + memory/ Markdown + todo.json）。
//   - internal/llm：OpenAI / Anthropic 协议适配、协议修复与带外护栏。
//   - internal/mcp：双管 MCP 客户端引擎与工具限定名注册表。
//
// 宿主通过 [New] 装配 [Instance]，再调用 [Instance.Start] 与 [Instance.Run]
// 驱动生命周期；[Instance.Close] 负责关闭 MCP 会话与状态库。
// 所有外部事件统一经 MCP 通道注入，不提供旁路投递或调试入口。
//
// 公开配置见 [Config]，可选装配项见 [Option]（如 [WithEndpoint]、[WithEmbeddedMCP]、
// [WithMemoryStore]、[WithTodoStore]、[WithLogger]）。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - botcore.go：[Instance] 定义、[New] 直接装配与生命周期方法
//   - config.go：[Config]、[LLMConfig]、[EndpointConfig] 与默认值校验
//   - options.go：[Option] 可选装配项
//   - types.go：公开类型、接口、常量与哨兵错误
package botcore
