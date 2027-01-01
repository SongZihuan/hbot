package ops

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbot/secret"
)

// SealPublicKey fetches the server's X25519 envelope encryption public key.
func (c *Client) SealPublicKey(ctx context.Context) ([]byte, error) {
	var resp struct {
		Algorithm string `json:"algorithm"`
		PublicKey string `json:"public_key"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/ops/secrets/public-key", true, nil, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Algorithm) != secret.SealAlgorithm {
		return nil, fmt.Errorf("client/ops: unsupported seal algorithm %q", resp.Algorithm)
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(resp.PublicKey))
}

// SetSecret fetches the server's X25519 public key, seals value, and PUTs the envelope.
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
	return c.doJSON(ctx, http.MethodPut, path, true, map[string]string{
		"algorithm":  secret.SealAlgorithm,
		"ciphertext": base64.StdEncoding.EncodeToString(sealed),
	}, nil)
}

// ListSecrets lists stored secret scope names for botID.
func (c *Client) ListSecrets(ctx context.Context, botID string) ([]string, error) {
	var resp struct {
		Secrets []string `json:"secrets"`
	}
	path := "/v1/ops/bots/" + url.PathEscape(botID) + "/secrets"
	err := c.doJSON(ctx, http.MethodGet, path, true, nil, &resp)
	return resp.Secrets, err
}

// DeleteSecret deletes a stored secret scope for botID.
func (c *Client) DeleteSecret(ctx context.Context, botID, scope string) error {
	path := "/v1/ops/bots/" + url.PathEscape(botID) + "/secrets/" + url.PathEscape(scope)
	return c.doJSON(ctx, http.MethodDelete, path, true, nil, nil)
}
