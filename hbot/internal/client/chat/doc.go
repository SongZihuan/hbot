// Package chat 是开发对话通道的薄 IRC 客户端。
//
// 它以调用方指定的昵称连接外部 IRC 服务器，向 bot 发私聊。
// 服务器确认 draft/chathistory 时才读取历史；否则只使用标准 IRC 的注册、昵称和 PRIVMSG。
// --follow 在断线后自行退避重连；若服务器支持历史，会按 msgid 补读并去重。
// 本包不经过 Ops 鉴权，也不导入 server 或 irc 起步模块。
package chat
