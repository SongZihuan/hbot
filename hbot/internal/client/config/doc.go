// Package config 负责持久化 `~/.hbot/client.yaml` 中的远程 Ops 客户端连接配置。
//
// 本包仅保存控制面地址与管理员令牌，绝不保存任何 Bot 运行时密钥（如 LLM Key 或 Telegram Token）。
package config
