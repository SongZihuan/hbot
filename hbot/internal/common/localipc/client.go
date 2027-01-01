package localipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

// JSONRequest 描述经 Unix 域套接字发送的一次 JSON 控制面请求。
type JSONRequest struct {
	// Method 是 HTTP 请求方法（如 GET、POST）。
	Method string
	// Path 是控制面相对路径；缺少前导斜杠时会自动补齐。
	Path string
	// In 是可选的 JSON 请求体对象；为 nil 时不发送请求体。
	In any
	// Out 是可选的 JSON 响应体接收指针；为 nil 时忽略响应体。
	Out any
}

// Client 通过 Unix 域套接字调用 [Server] 控制接口。
type Client struct {
	// path 是目标 Unix 域套接字文件路径，用于构造连接错误上下文。
	path string
	// hc 是已配置 Unix 拨号器与超时的底层 HTTP 客户端。
	hc *http.Client
}

// NewClient 创建一个拨号到 socketPath 的 [Client]。
//
// 当 timeout 小于等于 0 时使用 [DefaultTimeout]。
func NewClient(socketPath string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Client{path: socketPath, hc: &http.Client{Timeout: timeout, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			if err != nil {
				return nil, wrapDialError(socketPath, err)
			}
			return conn, nil
		},
	}}}
}

// Status 请求 GET /status 并返回控制服务端状态。
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.DoJSON(ctx, JSONRequest{Method: http.MethodGet, Path: "/status", Out: &st})
	return st, err
}

// Stop 请求 POST /stop 触发控制服务端优雅停机。
func (c *Client) Stop(ctx context.Context) error {
	return c.DoJSON(ctx, JSONRequest{Method: http.MethodPost, Path: "/stop"})
}

// DoJSON 通过 Unix 域套接字发送 [JSONRequest] 并按需解码 JSON 响应。
func (c *Client) DoJSON(ctx context.Context, req JSONRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	path := req.Path
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	var body io.Reader
	if req.In != nil {
		raw, err := json.Marshal(req.In)
		if err != nil {
			return fmt.Errorf("localipc: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, "http://localipc"+path, body)
	if err != nil {
		return err
	}
	if req.In != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return wrapDialError(c.path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return decodeJSONResponse(resp, req)
}

// decodeJSONResponse 校验 HTTP 状态码并按需把响应体反序列化到 req.Out。
func decodeJSONResponse(resp *http.Response, req JSONRequest) error {
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("localipc: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && strings.TrimSpace(errBody.Error) != "" {
			return errors.New(strings.TrimSpace(errBody.Error))
		}
		return fmt.Errorf("localipc: %s %s: HTTP %d", req.Method, req.Path, resp.StatusCode)
	}
	if req.Out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, req.Out); err != nil {
		return fmt.Errorf("localipc: decode response: %w", err)
	}
	return nil
}

// wrapDialError 将套接字不存在或拒绝连接等拨号错误统一包装为 [ErrNotRunning]。
func wrapDialError(path string, err error) error {
	if err == nil || errors.Is(err, ErrNotRunning) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("localipc: %w", err)
	}
	var op *net.OpError
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || (errors.As(err, &op) && op.Op == "dial") {
		return fmt.Errorf("%w: %s: %w", ErrNotRunning, path, err)
	}
	return fmt.Errorf("localipc: %w", err)
}
