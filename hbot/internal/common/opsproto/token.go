package opsproto

import "time"

// TokenInfo 描述已持久化 Admin Token 的元数据，不包含明文令牌值。
type TokenInfo struct {
	// ID 是令牌的稳定标识符。
	ID string `json:"id"`
	// Label 是令牌的可选备注标签。
	Label string `json:"label,omitempty"`
	// CreatedAt 是令牌创建时的 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// Revoked 指示该令牌是否已被吊销。
	Revoked bool `json:"revoked"`
}

// IssuedToken 在签发新 Admin Token 时返回，仅这一次包含明文令牌。
type IssuedToken struct {
	TokenInfo
	// Token 是新签发的 Admin Token 明文。
	Token string `json:"token"`
}

// TokenListResponse 描述 GET /v1/ops/tokens 的响应体。
type TokenListResponse struct {
	// Tokens 是全部 Admin Token 元数据列表。
	Tokens []TokenInfo `json:"tokens"`
}

// IssueTokenRequest 描述 POST /v1/ops/tokens 的可选请求体。
type IssueTokenRequest struct {
	// Label 是新令牌的可选备注标签。
	Label string `json:"label"`
}
