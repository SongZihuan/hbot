// Package engine 实现 botcore 的单一主体核心域：事件循环、收件箱、时间线及共享契约。
//
// 本包仅依赖 Go 标准库，不导入任何同级 internal 包或 contract。
// 外部适配器（internal/state、internal/llm、internal/mcp、internal/star）
// 单向依赖本包导出的端口接口、值类型与哨兵错误，形成经典六边形架构。
//
// [Engine] 在 [New] 时装配 [Store]、[EventSource]、[Model]、[Toolset] 与 [Program] 端口；
// 收件箱（[inboxService]）与时间线（[timelineManager]）内聚在包内，不对外暴露多余抽象。
// 每次调用 [Engine.Run] 会现场装配独立的 [runContext]
// （事件通道与对称 O/T/A 跟踪表），退出时完整回收。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - errors.go：统一哨兵错误
//   - types.go、events.go：核心值类型、事件、状态视图、指令与共享协议常量
//   - ports.go：外部适配器实现的最小端口接口
//   - engine.go：[Engine] 实体、[New] 装配与公开入口
//   - run.go：[runContext] 生命周期、事件归约、指令分发与无状态 O/T/A 协程
//   - tracker.go：对称跟踪活跃 O/T/A 句柄、ThinkID 与动作超时
//   - inbox.go：收件箱去重、未读跟踪、失败记账与内置 inbox__* 工具集
//   - timeline.go：上下文组装、落盘提交与滚动摘要压缩
package engine
