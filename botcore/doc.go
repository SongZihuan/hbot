// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包按契约层、领域适配器层与过渡引擎层组织依赖：
//   - common/llm、common/mcp、common/store：仅依赖 Go 标准库的三个互不依赖契约包。
//   - llm：OpenAI / Anthropic 协议适配、协议修复与瞬时错误重试，仅依赖 common/llm。
//   - mcp：双管 MCP 客户端引擎与工具限定名注册表，仅依赖 common/mcp 与 contract。
//   - store：轻状态包持久化（SQLite WAL + memory/ Markdown），仅依赖 common/store。
//   - eventlog：按天切分的 JSONL 运行事件日志，与 state.db 分开存放。
//   - internal/engine：同步常驻主循环、统一待办队列、定时唤醒（cron）、时间线、长期记忆及契约间纯字段转换。
//
// 宿主通过 [New] 装配 [Instance]，再调用 [Instance.Start] 与 [Instance.Run]
// 驱动生命周期；[Instance.Close] 负责关闭 MCP 会话与状态库。
// 所有外部事件统一经 MCP 通道注入，不提供旁路投递或调试入口。
//
// 公开配置见 [Config]，可选装配项见 [Option]（如 [WithEndpoint]、[WithEmbeddedMCP]、[WithLogger]）。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - botcore.go：[Instance] 定义、[New] 装配与生命周期方法
//   - config.go：[Config]、[LLMConfig]、[EndpointConfig]、配置必需类型与默认值校验
//   - options.go：[Option] 可选装配项
//   - common/：三个互不依赖的契约包（llm、mcp、store）
//   - eventlog：事件日志写入、schema、脱敏与按天切换
package botcore
