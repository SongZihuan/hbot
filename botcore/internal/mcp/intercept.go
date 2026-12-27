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

// eventInterceptTransport wraps an mcp.Transport to capture SEP-3415
// notifications/events/* frames before go-sdk processes them, avoiding any fork
// of the upstream SDK.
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
		if c.onEvent != nil {
			var env contract.EventEnvelope
			if err := json.Unmarshal(req.Params, &env); err == nil {
				if env.EventName == "" {
					env.EventName = strings.TrimPrefix(req.Method, contract.MethodEventsNotificationPrefix)
				}
				if env.Timestamp.IsZero() {
					env.Timestamp = time.Now().UTC()
				}
				c.onEvent(env)
			}
		}
	}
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
