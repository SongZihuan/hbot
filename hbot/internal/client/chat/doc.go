// Package chat 是开发对话通道的薄 IRC 客户端。
//
// 它以调用方指定的昵称连接外部 IRC 服务器，向 bot 发私聊，并用 CHATHISTORY 读取历史。
// 本包不经过 Ops 鉴权，也不导入 server 或 irc 起步模块。
package chat
