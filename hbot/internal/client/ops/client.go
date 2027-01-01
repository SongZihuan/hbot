// Package ops implements the remote HTTP client for HBot /v1/ops/* endpoints.
package ops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/secret"
)

const (
	DefaultTimeout = 30 * time.Second
	maxRespBytes   = 4 << 20
)

// BotInfo mirrors the server's /v1/ops/bots item payload.
type BotInfo struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// Status mirrors GET /v1/ops/status.
type Status struct {
	Status        string    `json:"status"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	OpsAddr       string    `json:"ops_addr,omitempty"`
	Bots          []BotInfo `json:"bots"`
	SealPublicKey string    `json:"seal_public_key,omitempty"`
}

// TokenInfo mirrors persisted admin token metadata.
type TokenInfo struct {
	ID        string    `json:"id"`
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"revoked"`
}

// IssuedToken is returned once when issuing a new token.
type IssuedToken struct {
	TokenInfo
	Token string `json:"token"`
}

// PairResult mirrors POST /v1/ops/pair/exchange.
type PairResult struct {
	Token            string    `json:"token"`
	TokenID          string    `json:"token_id"`
	Label            string    `json:"label,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	RevokedOldTokens int       `json:"revoked_old_tokens,omitempty"`
}

// Client talks to a remote HBot /v1/ops/* control plane.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New validates baseURL and returns a Client.
func New(baseURL, token string, timeout time.Duration) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("client/ops: invalid ops url %q", baseURL)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{
		baseURL: baseURL,
		token:   strings.TrimSpace(token),
		http:    &http.Client{Timeout: timeout},
	}, nil
}

// RedeemPair exchanges a one-time pairing code for a persistent admin token.
func (c *Client) RedeemPair(ctx context.Context, code, label string) (PairResult, error) {
	var res PairResult
	err := c.doJSON(ctx, http.MethodPost, "/v1/ops/pair/exchange", false, map[string]string{
		"code":  strings.TrimSpace(code),
		"label": strings.TrimSpace(label),
	}, &res)
	return res, err
}

// Status queries GET /v1/ops/status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.doJSON(ctx, http.MethodGet, "/v1/ops/status", true, nil, &st)
	return st, err
}

// ListBots queries GET /v1/ops/bots.
func (c *Client) ListBots(ctx context.Context) ([]BotInfo, error) {
	var resp struct {
		Bots []BotInfo `json:"bots"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/v1/ops/bots", true, nil, &resp)
	return resp.Bots, err
}

// StartBot triggers POST /v1/ops/bots/{id}/start.
func (c *Client) StartBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/ops/bots/"+url.PathEscape(id)+"/start", true, nil, nil)
}

// StopBot triggers POST /v1/ops/bots/{id}/stop.
func (c *Client) StopBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/ops/bots/"+url.PathEscape(id)+"/stop", true, nil, nil)
}

// RestartBot triggers POST /v1/ops/bots/{id}/restart.
func (c *Client) RestartBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/ops/bots/"+url.PathEscape(id)+"/restart", true, nil, nil)
}

// GetBot 读取 GET /v1/ops/bots/{id} 返回的 YAML 定义。响应不含密钥值。
func (c *Client) GetBot(ctx context.Context, id string) ([]byte, error) {
	return c.doRaw(ctx, http.MethodGet, "/v1/ops/bots/"+url.PathEscape(id), nil)
}

// PushBot 把 YAML 定义 PUT 到 /v1/ops/bots/{id}。服务端先校验再原子落盘并热重启该 Bot。
func (c *Client) PushBot(ctx context.Context, id string, raw []byte) error {
	_, err := c.doRaw(ctx, http.MethodPut, "/v1/ops/bots/"+url.PathEscape(id), raw)
	return err
}

// DeleteBot 触发 DELETE /v1/ops/bots/{id}，停止 Bot 并删除定义文件。
func (c *Client) DeleteBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/ops/bots/"+url.PathEscape(id), true, nil, nil)
}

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

// Logs fetches the trailing lines of server.log.
func (c *Client) Logs(ctx context.Context, lines int, out io.Writer) error {
	if lines <= 0 {
		lines = 50
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/ops/logs?lines="+strconv.Itoa(lines), nil)
	if err != nil {
		return err
	}
	c.attachAuth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}

// ExportBundle downloads a bot's light state bundle to outPath.
func (c *Client) ExportBundle(ctx context.Context, botID, outPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/ops/bots/"+url.PathEscape(botID)+"/bundle", nil)
	if err != nil {
		return err
	}
	c.attachAuth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// ImportBundle uploads a bot's light state bundle from inPath.
func (c *Client) ImportBundle(ctx context.Context, botID, inPath string) error {
	f, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/ops/bots/"+url.PathEscape(botID)+"/bundle", f)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	c.attachAuth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	return nil
}

func (c *Client) attachAuth(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// doRaw 发送带鉴权的原始请求并返回响应体。PUT Bot 定义时 body 为 YAML。
func (c *Client) doRaw(ctx context.Context, method, path string, in []byte) ([]byte, error) {
	var body io.Reader
	if in != nil {
		body = bytes.NewReader(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/yaml")
	}
	c.attachAuth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodeError(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, auth bool, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		c.attachAuth(req)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	if out == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func decodeError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &payload) == nil && strings.TrimSpace(payload.Error) != "" {
		return fmt.Errorf("client/ops: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(payload.Error))
	}
	return fmt.Errorf("client/ops: HTTP %d", resp.StatusCode)
}
