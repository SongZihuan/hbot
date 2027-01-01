package ops

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
	"github.com/SongZihuan/hbot/secret"
)

// SealPublicKey 获取服务端的 X25519 信封加密公钥。
func (c *Client) SealPublicKey(ctx context.Context) ([]byte, error) {
	var resp opsproto.SealPublicKeyResponse
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodGet,
		path:   "/v1/ops/secrets/public-key",
		auth:   authRequired,
		out:    &resp,
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Algorithm) != secret.SealAlgorithm {
		return nil, fmt.Errorf("client/ops: unsupported seal algorithm %q", resp.Algorithm)
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(resp.PublicKey))
}

// SetSecret 获取服务端公钥，将 value 做 X25519 信封加密后 PUT 到指定 botID/scope。
func (c *Client) SetSecret(ctx context.Context, botID, scope, value string) error {
	pub, err := c.SealPublicKey(ctx)
	if err != nil {
		return err
	}
	sealed, err := secret.Seal(pub, value)
	if err != nil {
		return err
	}
	path := "/v1/ops/bots/" + url.PathEscape(botID) + "/secrets/" + url.PathEscape(scope)
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodPut,
		path:   path,
		auth:   authRequired,
		in: opsproto.SetSecretRequest{
			Algorithm:  secret.SealAlgorithm,
			Ciphertext: base64.StdEncoding.EncodeToString(sealed),
		},
	})
}

// ListSecrets 列出指定 botID 已存储的凭据 scope 名称（不含明文值）。
func (c *Client) ListSecrets(ctx context.Context, botID string) ([]string, error) {
	var resp opsproto.SecretListResponse
	path := "/v1/ops/bots/" + url.PathEscape(botID) + "/secrets"
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodGet,
		path:   path,
		auth:   authRequired,
		out:    &resp,
	})
	return resp.Secrets, err
}

// DeleteSecret 删除指定 botID 下的 scope 凭据条目。
func (c *Client) DeleteSecret(ctx context.Context, botID, scope string) error {
	path := "/v1/ops/bots/" + url.PathEscape(botID) + "/secrets/" + url.PathEscape(scope)
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodDelete,
		path:   path,
		auth:   authRequired,
	})
}
