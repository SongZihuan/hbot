package ops

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/common/opsproto"
)

// RedeemPair exchanges a one-time pairing code for a persistent admin token.
func (c *Client) RedeemPair(ctx context.Context, code, label string) (opsproto.PairRedeemResponse, error) {
	var res opsproto.PairRedeemResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/ops/pair/exchange", false, opsproto.PairRedeemRequest{
		Code:  strings.TrimSpace(code),
		Label: strings.TrimSpace(label),
	}, &res)
	return res, err
}

// Status queries GET /v1/ops/status.
func (c *Client) Status(ctx context.Context) (opsproto.Status, error) {
	var st opsproto.Status
	err := c.doJSON(ctx, http.MethodGet, "/v1/ops/status", true, nil, &st)
	return st, err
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
