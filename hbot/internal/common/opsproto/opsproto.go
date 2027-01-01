package opsproto

import "time"

// BotInfo 描述单个已配置 Bot 及其当前运行时状态。
type BotInfo struct {
	// ID 是 Bot 的唯一标识符，对应 bot.d/<id>.yaml 文件名。
	ID string `json:"id"`
	// Provider 是当前 LLM 提供商名称（如 openai、anthropic）。
	Provider string `json:"provider"`
	// Model 是当前 LLM 模型名称。
	Model string `json:"model"`
	// State 是 Bot 当前状态（如 running、stopped、failed）。
	State string `json:"state"`
	// StartedAt 是最近一次成功启动的 UTC 时间；未运行时省略。
	StartedAt time.Time `json:"started_at,omitzero"`
	// LastError 是最近一次启动或初始化失败的原因；正常时为空。
	LastError string `json:"last_error,omitempty"`
}

// Status 描述 GET /v1/ops/status 返回的服务端整体状态。
type Status struct {
	// Status 是服务端当前运行状态，正常运行为 running。
	Status string `json:"status"`
	// Version 是服务端构建版本号。
	Version string `json:"version"`
	// StartedAt 是服务端 Ops 控制面的启动 UTC 时间。
	StartedAt time.Time `json:"started_at"`
	// OpsAddr 是 Ops HTTP 服务监听地址；未启用时为空。
	OpsAddr string `json:"ops_addr,omitempty"`
	// Bots 是已配置及加载失败的 Bot 状态列表。
	Bots []BotInfo `json:"bots"`
	// SealPublicKey 是服务端 X25519 信封加密公钥（Base64 编码）；密钥库不可用时为空。
	SealPublicKey string `json:"seal_public_key,omitempty"`
}

// BotListResponse 描述 GET /v1/ops/bots 的响应体。
type BotListResponse struct {
	// Bots 是当前服务端管理的全部 Bot 状态列表。
	Bots []BotInfo `json:"bots"`
}

// ErrorResponse 描述 Ops HTTP 与控制 socket 返回的统一错误响应体。
type ErrorResponse struct {
	// Error 是面向调用方的错误描述文本。
	Error string `json:"error"`
}
