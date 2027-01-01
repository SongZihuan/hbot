package ops

import (
	"context"
	"net/http"
	"net/url"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
)

// ListBots queries GET /v1/ops/bots.
func (c *Client) ListBots(ctx context.Context) ([]opsproto.BotInfo, error) {
	var resp opsproto.BotListResponse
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
