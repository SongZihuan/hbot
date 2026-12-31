// Package engine 实现 botcore 的单一主体核心域：同步常驻主循环、统一待办队列、时间线、记忆及共享契约。
//
// 本包仅依赖 Go 标准库，不导入任何同级 internal 包或 contract。
// 外部适配器（internal/store、internal/llm、internal/mcp）
// 单向依赖本包导出的端口接口、值类型与哨兵错误，形成经典六边形架构。
//
// [Engine] 在 [New] 时装配 [TimelineStore]、[TodoStore]、[MemoryStore]、[EventSource]、[Model] 与 [Toolset] 端口。
// [Engine.Run] 先恢复全部持久化待办（失败直接报错），再启动后台事件源协程并驱动同步常驻主循环：
// 待办队列不空就同步调用模型与工具；队列为空时阻塞等待容量为 1 的唤醒通道，不忙轮询。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - errors.go：统一哨兵错误
//   - types.go：核心值类型、待办状态与内置工具常量
//   - ports.go：外部适配器实现的最小端口接口
//   - engine.go：[Engine] 实体、[New] 装配与公开入口
//   - run.go：同步常驻主循环、唤醒信号、串行工具执行与过渡期 clock 推迟调度
//   - todo.go：统一待办队列服务与内置 todo__* 工具集
//   - memory.go：长期记忆上下文快照与内置 memory__* 工具集
//   - timeline.go：上下文组装、落盘提交与滚动摘要压缩
package engine