package ops

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
)

// ListTokens lists Ops admin token metadata.
func (c *Client) ListTokens(ctx context.Context) ([]opsproto.TokenInfo, error) {
	var resp opsproto.TokenListResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/ops/tokens", true, nil, &resp)
	return resp.Tokens, err
}

// IssueToken issues a new Ops admin token.
func (c *Client) IssueToken(ctx context.Context, label string) (opsproto.IssuedToken, error) {
	var resp opsproto.IssuedToken
	err := c.doJSON(ctx, http.MethodPost, "/v1/ops/tokens", true, opsproto.IssueTokenRequest{Label: strings.TrimSpace(label)}, &resp)
	return resp, err
}

// RevokeToken revokes an Ops admin token by ID.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/ops/tokens/"+url.PathEscape(id), true, nil, nil)
}
