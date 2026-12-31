// Package store 持久化单个 Bot 的轻状态包。
//
// 本包统一管理 <dataDir> 下的 manifest.json、state.db（SQLite WAL）、memory/（Markdown）
// 与 todo.json，完整实现 [engine.Store]、[engine.CursorReader]、[engine.MemoryStore]
// 与 [engine.TodoStore]。
//
// 事件入队与游标推进在同一事务中完成，重复 event_id 会被幂等忽略但仍推进 cursor。
// 记忆文件与待办文件采用独立临时文件加 rename 原子写入，避免异常退出产生半截内容。
// 首次打开旧数据目录且 todo.json 不存在时，会将 workboard.json 迁移为 todo.json。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - store.go：[Open] 打开轻状态包、建表、加载 todo.json 与 [Manifest] 定义
//   - timeline.go：时间线追加、读取、压缩与摘要
//   - inbox.go、cursor.go：收件箱与事件位点
//   - memory.go：memory/ 目录下的 Markdown 记忆读写与关键词检索
//   - todo.go：todo.json 下的待办任务卡片增改完查
package store
