// Package eventlog 把 botcore 运行事件写成按天切分的 JSONL 文件。
//
// 本包只负责落盘基础设施：稳定 schema、脱敏、截断、按天切换与过期清理。
// 引擎节点埋点由后续改动调用 [Logger.Emit]，本包不进入模型工具列表，也不改写思考流程。
// 事件文件位于 <dataDir>/events/YYYY-MM-DD.jsonl，与 state.db 完全分开。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - eventlog.go：[Logger] 打开、写入与关闭
//   - schema.go：事件类型、公共字段与载荷字段常量
//   - handler.go：把 slog 记录编码为单行 JSON 的 Handler
//   - rotate.go：按本地日历日切换文件并清理过期日志
//   - redact.go：已知密钥与常见密钥格式脱敏，以及 64KiB 截断
package eventlog
