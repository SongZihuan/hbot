// Package service 连接外部 IRC 服务器，缓冲发给本 nick 的私聊，并按行长拆分发出回复。
//
// 本包不依赖 MCP。断线后由 irc-go 自动重连；密码只从调用方传入的 [Config] 读取。
// 发送后会在 [Config.SendAckTimeout] 内等待针对该目标的失败数字回复，避免把未送达当成成功。
package service
