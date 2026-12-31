// Package engine 实现 botcore 的单一主体核心域：确定性事件循环、收件箱、时间线、记忆、待办及共享契约。
//
// 本包仅依赖 Go 标准库，不导入任何同级 internal 包或 contract。
// 外部适配器（internal/store、internal/llm、internal/mcp）
// 单向依赖本包导出的端口接口、值类型与哨兵错误，形成经典六边形架构。
//
// [Engine] 在 [New] 时装配 [Store]、[MemoryStore]、[TodoStore]、[EventSource]、[Model] 与 [Toolset] 端口；
// 收件箱（[inboxService]）、时间线（[timelineManager]）、记忆（[memoryService]）与待办（[todoService]）
// 全部内聚在包内，保证每次思考前自动注入记忆与活跃待办上下文，无需外部脚本编排。
// 每次调用 [Engine.Run] 会现场装配独立的 [runContext]
// （事件通道与对称 O/T/A 跟踪表），退出时完整回收。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - errors.go：统一哨兵错误
//   - types.go、events.go：核心值类型、事件与共享协议常量
//   - ports.go：外部适配器实现的最小端口接口
//   - engine.go：[Engine] 实体、[New] 装配与公开入口
//   - run.go：[runContext] 生命周期、确定性 O/T/A 状态机与无状态工作协程
//   - tracker.go：对称跟踪活跃 O/T/A 句柄、ThinkID 与动作超时
//   - inbox.go：收件箱去重、未读跟踪、失败记账与内置 inbox__* 工具集
//   - memory.go：长期记忆上下文快照与内置 memory__* 工具集
//   - todo.go：活跃待办上下文快照与内置 todo__* 工具集
//   - timeline.go：上下文组装、落盘提交与滚动摘要压缩
package engine
