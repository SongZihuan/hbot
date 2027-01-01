// Package store 持久化单个 Bot 的轻状态包。
//
// 本包统一管理 <dataDir> 下的 manifest.json、state.db（SQLite WAL）与 memory/（Markdown），
// 仅依赖 common/store 契约包，实现其中的 Store、TimelineStore、TodoStore、JobStore、CronStore、CursorReader 与 MemoryStore。
//
// 外部观察入队与游标推进在同一事务中完成，重复 (source, event_id) 会被幂等忽略但仍推进 cursor。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - store.go：[Open] 打开轻状态包、建表事务与 [Manifest] 定义
//   - timeline.go：时间线追加、读取、压缩与摘要
//   - todo.go：统一待办队列与事件去重入队
//   - job.go：持久化后台任务表与终态/中断原子入队
//   - cron.go：持久化定时唤醒表与到点原子入队
//   - cron_obs.go：到点定时转待办观察记录与事务写入
//   - cursor.go：上游事件消费游标
//   - memory.go：memory/ 目录下的 Markdown 记忆读写与关键词检索
package store
