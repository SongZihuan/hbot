// Package state 持久化单个 Bot 的运行期轻状态包。
//
// 本包基于 SQLite WAL 实现 [engine.Store]、[engine.CursorReader] 与 [engine.ProgramStore]，
// 管理时间线、滚动摘要、事件收件箱、上游消费位点，以及 Starlark 编排程序（programs）。
//
// [Open] 会在 dataDir 下准备 manifest.json、state.db 与 memory/ 目录。
// 事件入队与位点推进在同一事务中完成，重复 event_id 会被幂等忽略但仍推进 cursor。
// 编排程序通过 [SQLiteStore.PutProgram] 写入并自增版本号。
// 磁盘上的 memory/ 目录由外部笔记模块管理，本包不读写其中内容。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - state.go：[Open] 打开轻状态包、建表与 Manifest 定义
//   - timeline.go：时间线追加、读取、压缩与摘要
//   - inbox.go、cursor.go：收件箱与事件位点
//   - program.go：Starlark 编排程序读写与版本递增
package state
