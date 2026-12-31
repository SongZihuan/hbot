// Package engine 实现 botcore 的单一主体核心域：同步常驻主循环、统一待办队列、时间线、记忆及共享契约。
//
// 本包仅依赖 Go 标准库，不导入任何同级 internal 包或 contract。
// 运行事件经可选的 [EventSink] 送出，不进入模型工具列表，也不改变思考与执行流程。
// 外部适配器（internal/store、internal/llm、internal/mcp）
// 单向依赖本包导出的端口接口、值类型与哨兵错误，形成经典六边形架构。
//
// [Engine] 在 [New] 时装配 [TimelineStore]、[TodoStore]、[MemoryStore]、[EventSource]、[Model] 与 [Toolset] 端口。
// [Engine.Run] 先恢复全部持久化待办（失败直接报错），再启动后台事件源协程并驱动同步常驻主循环：
// 待办队列不空就同步调用模型与工具（上一轮未处理的待办保留在队列中并在下一轮附带明确提醒，不设唤醒上限或死信）；队列为空时阻塞等待容量为 1 的唤醒通道，不忙轮询。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖方向与阅读顺序
//   - errors.go：统一哨兵错误
//   - types.go：核心值类型、待办状态与内置工具常量
//   - ports.go：外部适配器实现的最小端口接口
//   - events.go：运行事件槽与模型/工具埋点辅助
//   - events_queue.go：待办、cron、打断与后台任务埋点辅助
//   - engine.go：[Engine] 实体、[New] 装配与公开入口
//   - run.go：同步常驻主循环、唤醒信号与串行工具执行
//   - timeout.go：工具前后台超时策略、校验、Schema 注入与参数剥离
//   - job_types.go：后台任务值类型、状态枚举与协调器结构
//   - job.go：后台任务管理器、并发上限、竞态消除与重启中断恢复
//   - urgent.go：突发思考时的立即转后台/取消不等待、未执行配对结果与超时失败文案
//   - job_tools.go：内置 job__status / job__cancel 工具与回执/通知格式
//   - job_mem.go：内存版 [JobStore] 默认回退实现
//   - cron_types.go：定时唤醒值类型、状态枚举与时间解析辅助
//   - cron.go：引擎内定时调度后台协程与内置 cron__* 工具集
//   - cron_mem.go：内存版 [CronStore] 默认回退实现
//   - todo.go：统一待办队列服务与内置 todo__* 工具集
//   - memory.go：长期记忆上下文快照与内置 memory__* 工具集
//   - timeline.go：上下文组装、落盘提交与滚动摘要压缩
package engine