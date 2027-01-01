package ops

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
)

// RedeemPair 使用一次性配对码向服务端兑换持久化管理员令牌。
func (c *Client) RedeemPair(ctx context.Context, code, label string) (opsproto.PairRedeemResponse, error) {
	var res opsproto.PairRedeemResponse
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodPost,
		path:   "/v1/ops/pair/exchange",
		auth:   authNone,
		in: opsproto.PairRedeemRequest{
			Code:  strings.TrimSpace(code),
			Label: strings.TrimSpace(label),
		},
		out: &res,
	})
	return res, err
}

// Status 查询 GET /v1/ops/status 获取服务端整体状态。
func (c *Client) Status(ctx context.Context) (opsproto.Status, error) {
	var st opsproto.Status
	err := c.doJSON(ctx, jsonRequest{
		method: http.MethodGet,
		path:   "/v1/ops/status",
		auth:   authRequired,
		out:    &st,
	})
	return st, err
}

// Logs 获取远端 `server.log` 的末尾 lines 行并写入 out。
//
// 当 lines 小于等于 0 时默认为 50 行。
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
