package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultTimeout 是未显式指定超时时使用的默认 HTTP 请求超时。
	DefaultTimeout = 30 * time.Second
	// maxRespBytes 是 JSON 或 YAML 响应体的读取上限，防止异常响应耗尽内存。
	maxRespBytes = 4 << 20
)

// authMode 表示请求是否附带 Bearer 鉴权头。
type authMode int

const (
	// authRequired 在请求头中附带 Bearer 管理员令牌。
	authRequired authMode = iota
	// authNone 不附带鉴权头，仅用于配对码兑换等公开端点。
	authNone
)

// jsonRequest 描述一次发往远端 Ops API 的 JSON 请求。
type jsonRequest struct {
	// method 是 HTTP 请求方法。
	method string
	// path 是以 `/v1/ops/` 开头的接口路径。
	path string
	// auth 决定是否附加 Bearer 鉴权头。
	auth authMode
	// in 是可选的请求体对象；为 nil 时不发送请求体。
	in any
	// out 是可选的响应体接收指针；为 nil 时忽略响应体。
	out any
}

// Client 封装与远端 HBot `/v1/ops/*` 控制面交互的 HTTP 客户端。
type Client struct {
	// baseURL 是去除末尾斜杠后的控制面基础地址。
	baseURL string
	// token 是用于 Bearer 鉴权的管理员令牌；配对阶段可为空。
	token string
	// http 是配置了超时的底层 HTTP 客户端。
	http *http.Client
}

// New 校验 baseURL 并返回 [Client]。
//
// 当 timeout 小于等于 0 时使用 [DefaultTimeout]。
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

// attachAuth 在客户端持有令牌时向 req 写入 Authorization Bearer 头。
func (c *Client) attachAuth(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// doRaw 发送带鉴权的原始请求并返回响应体。PUT Bot 定义时请求体为 YAML。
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

// doJSON 按 [jsonRequest] 发送 JSON 请求并按需解码响应体。
func (c *Client) doJSON(ctx context.Context, r jsonRequest) error {
	var body io.Reader
	if r.in != nil {
		raw, err := json.Marshal(r.in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, c.baseURL+r.path, body)
	if err != nil {
		return err
	}
	if r.in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.auth == authRequired {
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
	if r.out == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, r.out)
}

// decodeError 从非 2xx HTTP 响应中提取服务端错误消息并包装为 error。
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
