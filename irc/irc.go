package irc

import (
	"context"

	"github.com/SongZihuan/hbot/irc/internal/mcp"
	"github.com/SongZihuan/hbot/irc/internal/service"
)

// Service 连接 IRC 服务器并缓冲发给本 nick 的私聊。
type Service = service.Service

// Config 配置 IRC 服务。
type Config = service.Config

// Server 是内嵌 IRC MCP 服务器。
type Server = mcp.Server

// ErrInvalidConfig 表示 IRC Config 未通过校验。
var ErrInvalidConfig = service.ErrInvalidConfig

// EventMessage 是收到私聊时发出的 SEP-3415 事件名。
const EventMessage = service.EventMessage

// NewService 打开 IRC 服务。它不会立刻连接服务器。
func NewService(cfg Config) (*Service, error) {
	return service.New(cfg)
}

// NewServer 把 svc 适配为内嵌 MCP 服务器。
func NewServer(svc *Service) (*Server, error) {
	if svc == nil {
		return mcp.New(nil)
	}
	return mcp.New(providerAdapter{svc: svc})
}

// providerAdapter 把 service.Service 适配为 mcp.Provider，避免 mcp 包直接依赖 service。
type providerAdapter struct{ svc *service.Service }

// Run 维持 IRC 连接直到 ctx 取消。
func (a providerAdapter) Run(ctx context.Context) { a.svc.Run(ctx) }

// Send 向 nick 发送文本并返回投递结果。
func (a providerAdapter) Send(ctx context.Context, nick, text string) (mcp.Sent, error) {
	msg, err := a.svc.Send(ctx, nick, text)
	if err != nil {
		return mcp.Sent{}, err
	}
	return mcp.Sent{Nick: msg.Nick, Lines: msg.Lines}, nil
}

// Events 读取入站私聊缓冲并转换成 MCP 记录。
func (a providerAdapter) Events(cursor string, limit int) mcp.EventPage {
	page := a.svc.Events(cursor, limit)
	if len(page.Events) == 0 {
		return mcp.EventPage{Next: page.Next, HasMore: page.HasMore, Wait: page.Wait}
	}
	out := make([]mcp.Recorded, len(page.Events))
	for i, ev := range page.Events {
		out[i] = mcp.Recorded{
			EventID:   ev.EventID,
			EventName: ev.EventName,
			Cursor:    ev.Cursor,
			Timestamp: ev.Timestamp,
			Data:      ev.Data,
		}
	}
	return mcp.EventPage{Events: out, Next: page.Next, HasMore: page.HasMore, Wait: page.Wait}
}
