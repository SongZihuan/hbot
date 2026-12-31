// Package service 连接外部 IRC 服务器，缓冲发给本 nick 的私聊，并按行长拆分发出回复。
//
// 本包不依赖 MCP。断线后由 irc-go 自动重连；密码只从调用方传入的 [Config] 读取。
package service
