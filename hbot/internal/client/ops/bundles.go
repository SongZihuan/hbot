package ops

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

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
