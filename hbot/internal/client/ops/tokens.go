package ops

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// ListTokens lists Ops admin token metadata.
func (c *Client) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	var resp struct {
		Tokens []TokenInfo `json:"tokens"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/ops/tokens", true, nil, &resp)
	return resp.Tokens, err
}

// IssueToken issues a new Ops admin token.
func (c *Client) IssueToken(ctx context.Context, label string) (IssuedToken, error) {
	var resp IssuedToken
	err := c.doJSON(ctx, http.MethodPost, "/v1/ops/tokens", true, map[string]string{"label": strings.TrimSpace(label)}, &resp)
	return resp, err
}

// RevokeToken revokes an Ops admin token by ID.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/ops/tokens/"+url.PathEscape(id), true, nil, nil)
}
