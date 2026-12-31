// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包采用经典六边形架构：核心域 [internal/engine] 仅依赖 Go 标准库，
// 三个外部适配器单向依赖 engine 导出的端口、值类型与哨兵错误，彼此零横向依赖：
//   - internal/engine：同步常驻主循环、统一待办队列、定时唤醒（cron）、时间线、长期记忆及共享端口/类型/错误。
//   - internal/store：轻状态包持久化（SQLite WAL 统一保存 timeline/todos/background_jobs/cron_jobs/event_cursors + memory/ Markdown）。
//   - internal/llm：OpenAI / Anthropic 协议适配、协议修复与带外护栏。
//   - internal/mcp：双管 MCP 客户端引擎与工具限定名注册表。
//   - internal/eventlog：按天切分的 JSONL 运行事件日志，与 state.db 分开存放。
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
//   - store_wrap.go：自定义 [TodoStore] 时的游标、后台任务与定时通知转发包装
//   - config.go：[Config]、[LLMConfig]、[EndpointConfig] 与默认值校验
//   - options.go：[Option] 可选装配项
//   - types.go：公开类型、接口、常量与哨兵错误
//   - internal/eventlog：事件日志写入、schema、脱敏与按天切换
package botcore