// Package botcore 是可嵌入的单一主体（Single Mind）Bot 微内核。
//
// 本包按三层结构组织依赖（见 .go-arch-lint.yml）：
//   - 上层（根包 botcore）：主循环、跨领域协调、契约间转换、运行事件适配与装配。
//   - 中层（领域包）：todo、cron、job、timeline、memory、llm、mcp、store、eventlog。
//     中层包之间互不导入，只导入 common 下的契约包（mcp 另依赖 contract 线协议），不导入根包。
//   - 下层（契约包）：common/llm、common/mcp、common/store，仅依赖 Go 标准库，三者互不导入。
//
// 宿主通过 [New] 装配 [Instance]，再调用 [Instance.Start] 完成启动并在后台运行主循环；
// [Instance.Close] 负责停止主循环并关闭 MCP 会话、状态库与事件日志。
// 所有外部事件统一经 MCP 通道注入，不提供旁路投递或调试入口。
//
// 公开配置见 [Config]，可选装配项见 [Option]（如 [WithEndpoint]、[WithEmbeddedMCP]、[WithLogger]）。
//
// 推荐阅读顺序：
//   - doc.go：包职责、三层依赖规则与阅读顺序
//   - botcore.go：[Instance] 定义、[New] 装配与 Start/Close 生命周期
//   - config.go：[Config]、[LLMConfig]、[EndpointConfig]、[ToolTimeoutPolicy] 与校验
//   - options.go：[Option] 可选装配项
//   - new_runner.go：校验依赖、装配领域包与创建内部 [runner]
//   - startup.go：启动恢复、后台事件源与定时调度启停及回滚
//   - loop.go：纯主循环、待办读取、唤醒信号与失败退避
//   - step.go：单轮思考、助手消息落盘与串行工具执行
//   - think_request.go：记忆快照注入、请求组装与未处理待办提醒集合
//   - tool_registry.go：[toolset] 接口、工具聚合、路由定位与策略校验
//   - tool_exec.go：仅前台策略包装、工具执行入口与结果构造
//   - mcp_tools.go：MCP 工具集到内部 [toolset] 的适配器
//   - todo_defer.go：todo__defer 跨领域延后与关闭清理关联定时
//   - cron_tool_events.go：cron__schedule 成功后发出运行事件
//   - job_tool_events.go：job__cancel 成功后发出运行事件
//   - observation.go：MCP 观察记录转换与入队唤醒回调
//   - timeline_convert.go：common/llm 与 common/store 时间线消息纯字段转换
//   - round_messages.go：系统提示词与本轮上下文增量游标追踪
//   - events.go：轮次编号、运行事件埋点与 eventlog 适配
//   - timeout.go：超时策略校验、默认外部策略与 Schema 注入
package botcore
