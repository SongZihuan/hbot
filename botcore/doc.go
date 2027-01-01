// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包按三层结构组织依赖（见 .go-arch-lint.yml）：
//   - 上层（根包 botcore）：主循环、跨领域协调、契约间转换、运行事件适配与装配。
//   - 中层（领域包）：todo、cron、job、timeline、memory、llm、mcp、store、eventlog。
//     中层包之间互不导入，只导入 common 下的契约包（mcp 另依赖 contract 线协议），不导入根包。
//   - 下层（契约包）：common/llm、common/mcp、common/store，仅依赖 Go 标准库，三者互不导入。
//
// 宿主通过 [New] 装配 [Instance]，再调用 [Instance.Start] 与 [Instance.Run]
// 驱动生命周期；[Instance.Close] 负责关闭 MCP 会话、状态库与事件日志。
// 所有外部事件统一经 MCP 通道注入，不提供旁路投递或调试入口。
//
// 公开配置见 [Config]，可选装配项见 [Option]（如 [WithEndpoint]、[WithEmbeddedMCP]、[WithLogger]）。
//
// 推荐阅读顺序：
//   - doc.go：包职责、三层依赖规则与阅读顺序
//   - botcore.go：[Instance] 定义、[New] 装配与生命周期方法
//   - config.go：[Config]、[LLMConfig]、[EndpointConfig]、[ToolTimeoutPolicy] 与校验
//   - options.go：[Option] 可选装配项
//   - assembly.go：装配各适配器与领域包、统一工具集接口与仅前台超时包装
//   - loop.go：同步常驻主循环、事件源启停、唤醒信号、突发思考与失败退避
//   - coordinate.go：todo__defer、待办关闭清理定时与上下文快照等跨领域协调
//   - events.go：轮次编号、运行事件埋点与 eventlog 适配
//   - timeout.go：超时策略校验、默认外部策略与 Schema 注入
//   - convert.go：common/llm、common/mcp、common/store 之间的纯字段转换
package botcore
