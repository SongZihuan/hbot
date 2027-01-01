package ops

import (
	"context"
	"net/http"
	"net/url"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsapi"
)

// ListBots 查询 GET /v1/ops/bots 返回全部 Bot 的配置摘要与运行状态。
func (c *Client) ListBots(ctx context.Context) ([]opsapi.BotInfo, error) {
	var resp opsapi.BotListResponse
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodGet,
		path:   "/v1/ops/bots",
		auth:   authRequired,
		out:    &resp,
	})
	return resp.Bots, err
}

// StartBot 调用 POST /v1/ops/bots/{id}/start 启动单个 Bot。
func (c *Client) StartBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/bots/" + url.PathEscape(id) + "/start",
		auth:   authRequired,
	})
}

// StopBot 调用 POST /v1/ops/bots/{id}/stop 停止单个 Bot。
func (c *Client) StopBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/bots/" + url.PathEscape(id) + "/stop",
		auth:   authRequired,
	})
}

// RestartBot 调用 POST /v1/ops/bots/{id}/restart 重启单个 Bot 并重载最新密钥。
func (c *Client) RestartBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/bots/" + url.PathEscape(id) + "/restart",
		auth:   authRequired,
	})
}

// GetBot 读取 GET /v1/ops/bots/{id} 返回的 YAML 定义，响应不含密钥值。
func (c *Client) GetBot(ctx context.Context, id string) ([]byte, error) {
	return c.doRaw(ctx, http.MethodGet, "/v1/ops/bots/"+url.PathEscape(id), nil)
}

// CheckBot 调用 POST /v1/ops/bots/{id}/check 远程校验 Bot 定义，不写入数据库也不启停 Bot。
func (c *Client) CheckBot(ctx context.Context, id string, raw []byte) (opsapi.BotCheckResponse, error) {
	var resp opsapi.BotCheckResponse
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/bots/" + url.PathEscape(id) + "/check",
		auth:   authRequired,
		in:     opsapi.BotCheckRequest{DefinitionYAML: string(raw)},
		out:    &resp,
	})
	return resp, err
}

// PushBot 把 YAML 定义 PUT 到 /v1/ops/bots/{id}；服务端先校验再写入数据库，若正在运行则热重启该 Bot。
func (c *Client) PushBot(ctx context.Context, id string, raw []byte) error {
	_, err := c.doRaw(ctx, http.MethodPut, "/v1/ops/bots/"+url.PathEscape(id), raw)
	return err
}

// DeleteBot 触发 DELETE /v1/ops/bots/{id}，停止 Bot 并删除数据库中的定义（保留运行时状态）。
func (c *Client) DeleteBot(ctx context.Context, id string) error {
	return c.doJSON(ctx, jsonRequest{
		method: http.MethodDelete,
		path:   "/v1/ops/bots/" + url.PathEscape(id),
		auth:   authRequired,
	})
}
