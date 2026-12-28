package mcpclient

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/contract"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// eventInterceptTransport 包装 mcp.Transport，在 go-sdk 处理前截获
// SEP-3415 notifications/events/* 帧，从而无需 fork 上游 SDK。
type eventInterceptTransport struct {
	inner   mcp.Transport
	onEvent func(contract.EventEnvelope)
}

func (t *eventInterceptTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &eventInterceptConn{
		inner:   conn,
		onEvent: t.onEvent,
	}, nil
}

type eventInterceptConn struct {
	inner   mcp.Connection
	onEvent func(contract.EventEnvelope)
}

func (c *eventInterceptConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := c.inner.Read(ctx)
		if err != nil {
			return nil, err
		}
		req, ok := msg.(*jsonrpc.Request)
		if !ok || req.ID.IsValid() || !strings.HasPrefix(req.Method, contract.MethodEventsNotificationPrefix) {
			return msg, nil
		}
		c.captureEventNotification(req)
	}
}

func (c *eventInterceptConn) captureEventNotification(req *jsonrpc.Request) {
	if c.onEvent == nil {
		return
	}
	var env contract.EventEnvelope
	if err := json.Unmarshal(req.Params, &env); err != nil {
		return
	}
	if env.EventName == "" {
		env.EventName = strings.TrimPrefix(req.Method, contract.MethodEventsNotificationPrefix)
	}
	if env.Timestamp.IsZero() {
		env.Timestamp = time.Now().UTC()
	}
	c.onEvent(env)
}

func (c *eventInterceptConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	return c.inner.Write(ctx, msg)
}

func (c *eventInterceptConn) Close() error {
	return c.inner.Close()
}

func (c *eventInterceptConn) SessionID() string {
	return c.inner.SessionID()
}
