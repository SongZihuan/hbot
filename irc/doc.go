// Package irc 是 IRC 开发通道的门面：连接外部 IRC 服务器，把私聊收成 MCP 事件，并用工具回复。
//
// 本模块与 telegram/ 平级，不拉起或管理 IRC 服务器。宿主通过 [NewService] 与 [NewServer]
// 装配后，以 botcore.WithEmbeddedMCP("irc", ...) 挂到同一个 bot 上。
//
// 推荐阅读顺序：
//   - doc.go：包职责与阅读顺序
//   - irc.go：对外类型别名、[NewService] 与 [NewServer]
//   - internal/service：IRC 连接、重连、事件缓冲、按行长拆分发送，以及发送失败确认
//   - internal/mcp：send_message 工具与 SEP-3415 事件适配
package irc
