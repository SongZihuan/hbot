package opsproto

// SealPublicKeyResponse 描述 GET /v1/ops/secrets/public-key 返回的信封加密公钥。
type SealPublicKeyResponse struct {
	// Algorithm 是服务端要求的信封加密算法名称。
	Algorithm string `json:"algorithm"`
	// PublicKey 是 Base64 编码的 X25519 公钥字节。
	PublicKey string `json:"public_key"`
}

// SetSecretRequest 描述 PUT /v1/ops/bots/{id}/secrets/{scope} 的密文写入请求体。
type SetSecretRequest struct {
	// Algorithm 是客户端使用的信封加密算法名称，必须与服务端一致。
	Algorithm string `json:"algorithm"`
	// Ciphertext 是 Base64 编码后的信封密文。
	Ciphertext string `json:"ciphertext"`
}

// SecretListResponse 描述 GET /v1/ops/bots/{id}/secrets 的响应体。
type SecretListResponse struct {
	// Secrets 是已保存的凭据 scope 名称列表，不含明文值。
	Secrets []string `json:"secrets"`
}
