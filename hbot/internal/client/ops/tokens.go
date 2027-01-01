package ops

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
)

// ListTokens 获取全部 Ops 管理员令牌的元数据列表。
func (c *Client) ListTokens(ctx context.Context) ([]opsproto.TokenInfo, error) {
	var resp opsproto.TokenListResponse
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodGet,
		path:   "/v1/ops/tokens",
		auth:   authRequired,
		out:    &resp,
	})
	return resp.Tokens, err
}

// IssueToken 签发新的 Ops 管理员令牌，返回的明文令牌仅出现这一次。
func (c *Client) IssueToken(ctx context.Context, label string) (opsproto.IssuedToken, error) {
	var resp opsproto.IssuedToken
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/tokens",
		auth:   authRequired,
		in:     opsproto.IssueTokenRequest{Label: strings.TrimSpace(label)},
		out:    &resp,
	})
	return resp, err
}

// RevokeToken 按令牌 ID 吊销指定 Ops 管理员令牌。
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodDelete,
		path:   "/v1/ops/tokens/" + url.PathEscape(id),
		auth:   authRequired,
	})
}
