// Package store 持久化单个 Bot 的轻状态包。
//
// 本包统一管理 <dataDir> 下的 manifest.json、state.db（SQLite WAL）与 memory/（Markdown），
// 完整实现 [engine.Store]、[engine.TimelineStore]、[engine.TodoStore]、[engine.JobStore]、[engine.CursorReader] 与 [engine.MemoryStore]。
//
// 外部观察入队与游标推进在同一事务中完成，重复 (source, event_id) 会被幂等忽略但仍推进 cursor。
// 建表升级到 v4 时，会在单事务内把旧版 inbox 表及 todo.json / workboard.json 幂等迁入统一 todos 表。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - store.go：[Open] 打开轻状态包、建表事务与 [Manifest] 定义
//   - migrate.go：旧版 inbox、todo.json 与 workboard.json 数据迁移
//   - timeline.go：时间线追加、读取、压缩与摘要
//   - todo.go：统一待办队列与事件去重入队
//   - job.go：持久化后台任务表与终态/中断原子入队
//   - cursor.go：上游事件消费游标
//   - memory.go：memory/ 目录下的 Markdown 记忆读写与关键词检索
package store