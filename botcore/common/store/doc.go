// Package store 定义 botcore 轻状态包持久化契约接口、存储记录类型与存储层错误。
//
// 本包仅依赖 Go 标准库，不导入 common/llm、common/mcp、适配器或核心引擎。
// 时间线消息、外部观察、待办、记忆、后台任务、定时唤醒与事件游标均使用本包自有记录类型，
// 由上层使用方在与 common/llm、common/mcp 交互时做纯字段转换。
//
// 推荐阅读顺序：
//   - doc.go：包职责、依赖边界与阅读顺序
//   - store.go：[Store] 及各领域存储接口定义
//   - timeline.go：时间线消息、工具记录与滚动摘要类型
//   - todo.go：外部观察记录、待办队列与游标记录类型
//   - memory.go：长期记忆编辑输入与检索命中类型
//   - job.go：后台任务状态、记录与输入类型
//   - cron.go：定时唤醒状态、记录与触发结果类型
//   - errors.go：存储契约哨兵错误
package store
