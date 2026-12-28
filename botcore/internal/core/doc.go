// Package core 实现单一主体 Bot 的核心引擎 Engine。
//
// 本包定义 Model、MemoryStore、MCPHub、EventTriage 等端口，负责 Actor 双循环、
// Inbox 消费、单轮推理与工具循环、Timeline 压缩，以及 Hook / Routine 元能力。
// core 只依赖抽象端口，禁止导入同级 internal 实现包。
//
// Engine 在 MemoryStore 为空时可退化为内存态，便于单元测试与无持久化运行。
// 事件先经 Triage 决定 interrupt / inject / next_turn / passive / drop，
// 再进入持久化 Inbox；模型休眠前必须显式确认未读事件。
//
// 推荐阅读顺序：
//  1. doc.go：包职责与阅读顺序
//  2. core.go：Engine 定义、初始化与主循环入口
//  3. ingest.go：事件入队、Triage 与 Inbox 消费
//  4. turn.go、step.go、sleep.go：单轮上下文组装、模型步骤与休眠门禁
//  5. tools.go、compact.go：工具路由与 Timeline 压缩
//  6. ports.go、memory.go、model.go：端口与时间线数据结构
package core
