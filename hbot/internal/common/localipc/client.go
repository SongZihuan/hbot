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

// Client talks to a localipc Server over a Unix socket.
type Client struct {
	path string
	hc   *http.Client
}

// NewClient returns a Client that dials socketPath. Non-positive timeout uses DefaultTimeout.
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

// Status fetches GET /status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.DoJSON(ctx, http.MethodGet, "/status", nil, &st)
	return st, err
}

// Stop requests POST /stop so the server begins graceful shutdown.
func (c *Client) Stop(ctx context.Context) error {
	return c.DoJSON(ctx, http.MethodPost, "/stop", nil, nil)
}

// DoJSON sends an HTTP request over the Unix socket with optional JSON bodies.
func (c *Client) DoJSON(ctx context.Context, method, path string, in, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("localipc: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localipc"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return wrapDialError(c.path, err)
	}
	defer func() { _ = resp.Body.Close() }()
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
		return fmt.Errorf("localipc: %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("localipc: decode response: %w", err)
	}
	return nil
}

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
