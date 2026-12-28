// Package core 实现单一主体 Bot 的核心引擎 [Engine]。
//
// 本包定义 [Model]、[StateStore]、[MCPHub]、[EventTriage] 等端口，负责 Actor 双循环、
// Inbox 消费、单轮推理与工具循环、Timeline 压缩，以及 Hook / Routine 元能力。
// core 只依赖抽象端口，禁止导入同级 internal 实现包。
//
// [StateStore] 为 [Engine] 的必填端口；单测通过内存替身注入，不再提供空存储回退。
// 事件先经 Triage 决定 interrupt / inject / next_turn / passive / drop，
// 再进入持久化 Inbox；模型休眠前必须显式确认未读事件。
//
// 端到端主链路：
//   - MCP 收件
//   - 落盘 Inbox 并推进 cursor
//   - [Engine.signalWake] 唤醒主循环
//   - 消费未读批次
//   - 组装上下文并多步推理/调工具
//   - 休眠门禁通过后进入休眠
//
// 被动事件可积压到 [EngineConfig.PassiveMaxBatch] 或 [EngineConfig.PassiveMaxWait] 后再唤醒。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - core.go：[Engine] 定义、初始化与主循环入口
//   - ingest.go：事件入队、Triage 与 Inbox 消费
//   - turn.go、step.go、sleep.go：单轮上下文组装、模型步骤与休眠门禁
//   - tools.go、compact.go：工具路由与 Timeline 压缩
//   - ports.go、state.go、model.go：端口与时间线数据结构
package core
