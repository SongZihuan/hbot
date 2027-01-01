package opsproto

import "time"

// PairIssueRequest 是经本机 control.sock POST /pair 申请一次性配对码的请求体。
type PairIssueRequest struct {
	// Label 是签发后写入 Admin Token 元数据的可选备注标签。
	Label string `json:"label,omitempty"`
	// RevokeOld 为 true 时，在本次配对码被兑换成功后吊销全部既有 Admin Token。
	RevokeOld bool `json:"revoke_old,omitempty"`
}

// PairIssueResponse 是 POST /pair 返回的一次性配对码信息（仅存内存）。
type PairIssueResponse struct {
	// Code 是十六进制编码的一次性配对码明文。
	Code string `json:"code"`
	// Label 是申请时附带的可选备注标签。
	Label string `json:"label,omitempty"`
	// ExpiresAt 是配对码失效的 UTC 时间。
	ExpiresAt time.Time `json:"expires_at"`
	// RevokeOld 指示兑换成功后是否吊销既有 Admin Token。
	RevokeOld bool `json:"revoke_old,omitempty"`
}

// PairRedeemRequest 是 POST /v1/ops/pair/exchange 兑换配对码的请求体。
type PairRedeemRequest struct {
	// Code 是通过 hbot server pair 获取的一次性配对码。
	Code string `json:"code"`
	// Label 是客户端可选覆写的 Admin Token 标签；为空时沿用签发时标签。
	Label string `json:"label,omitempty"`
}

// PairRedeemResponse 是 POST /v1/ops/pair/exchange 成功兑换后返回的新令牌信息。
type PairRedeemResponse struct {
	// Token 是新签发的 Admin Token 明文，仅在本次响应中返回。
	Token string `json:"token"`
	// TokenID 是新令牌的稳定标识符，可用于后续吊销。
	TokenID string `json:"token_id"`
	// Label 是令牌的备注标签。
	Label string `json:"label,omitempty"`
	// CreatedAt 是令牌签发的 UTC 时间。
	CreatedAt time.Time `json:"created_at"`
	// RevokedOldTokens 是本次兑换同时吊销的既有令牌数量。
	RevokedOldTokens int `json:"revoked_old_tokens,omitempty"`
}
