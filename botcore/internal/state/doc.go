// Package state 持久化单个 Bot 的运行期状态。
//
// 本包基于 SQLite WAL 管理对话时间线、滚动摘要、事件收件箱、上游消费位点，
// 以及 Hook / Routine 扩展定义。它实现
// [github.com/SongZihuan/hbot/botcore/internal/core.StateStore]，
// 供内核在重启后恢复同一条连续时间线与未确认事件。
//
// [Open] 会在 dataDir 下准备 manifest.json、state.db 与 memory/ 目录。
// 事件入队与位点推进在同一事务中完成，重复 event_id 会被幂等忽略但仍推进 cursor。
// 磁盘上的 memory/ 目录由 notes 起步模块管理 Markdown 文件，本包不读写其中内容。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - state.go：[Open] 打开轻状态包、建表与关闭
//   - timeline.go：时间线追加、读取、压缩与摘要
//   - inbox.go、cursor.go：收件箱与事件位点
//   - extensions.go：Hook 与 Routine 的读写
package state
