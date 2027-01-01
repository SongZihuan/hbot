package opsapi

// BotCheckRequest 描述 POST /v1/ops/bots/{id}/check 的远程校验请求体。
type BotCheckRequest struct {
	// DefinitionYAML 是待校验的 Bot 定义 YAML 原文（保留 `${secret.名称}` 引用）。
	DefinitionYAML string `json:"definition_yaml"`
}

// BotCheckResponse 描述 POST /v1/ops/bots/{id}/check 的远程校验响应体。
type BotCheckResponse struct {
	// ID 是被校验的 Bot 标识符。
	ID string `json:"id"`
	// Valid 表示定义与引用的密钥是否全部通过校验。
	Valid bool `json:"valid"`
	// Error 是校验失败时的明确原因；通过时为空。
	Error string `json:"error,omitempty"`
}
