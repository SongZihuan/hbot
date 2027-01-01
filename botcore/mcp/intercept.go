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

// eventInterceptTransport 包装 mcp.Transport，在 go-sdk 处理前截获 SEP-3415 notifications/events/* 帧。
//
// 这样无需 fork 上游 SDK，也能把事件通知交给 [Hub]。
type eventInterceptTransport struct {
	inner   mcp.Transport
	onEvent func(contract.EventEnvelope)
}

// Connect 建立底层连接并套上事件拦截包装。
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

// eventInterceptConn 在读取时截获 SEP-3415 事件通知，其余帧原样交给 SDK。
type eventInterceptConn struct {
	inner   mcp.Connection
	onEvent func(contract.EventEnvelope)
}

// Read 读取下一帧。
//
// 若是事件通知则截获并继续读，避免 SDK 因未知通知失败；其余帧原样交给 SDK。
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

// captureEventNotification 解析事件通知并回调给 Hub 入队。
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

// Write 把出站帧原样写到底层连接。
func (c *eventInterceptConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	return c.inner.Write(ctx, msg)
}

// Close 关闭底层连接或状态库，并尽量做 WAL checkpoint。
func (c *eventInterceptConn) Close() error {
	return c.inner.Close()
}

// SessionID 返回底层连接的会话 ID。
func (c *eventInterceptConn) SessionID() string {
	return c.inner.SessionID()
}
