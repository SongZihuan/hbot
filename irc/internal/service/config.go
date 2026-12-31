package service

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ErrInvalidConfig 表示 IRC Config 未通过校验。
var ErrInvalidConfig = errors.New("irc: invalid config")

// EventMessage 是收到私聊时写入缓冲的事件名。
const EventMessage = "message"

// Config 保存 IRC 服务的纯 Go 配置。密码由宿主从 secret.db 填入，不出现在 YAML。
type Config struct {
	// Addr 是 IRC 服务器地址，例如 127.0.0.1:6667。
	Addr string
	// Nick 是 bot 在 IRC 上使用的昵称。
	Nick string
	// Password 是可选的服务器密码或 SASL 密码；空表示不认证。
	Password string
	// UseTLS 为 true 时使用 TLS 连接。
	UseTLS bool
	// EventBufferSize 是内存事件缓冲条数；<=0 时默认 512。
	EventBufferSize int
	// ReconnectFreq 是断线后重连间隔；<=0 时默认 2s。
	ReconnectFreq time.Duration
	// SendAckTimeout 是 PRIVMSG 写出后等待 401/404 等发送失败数字回复的窗口。
	// 窗口内没有针对该目标的错误则视为发送成功；<=0 时默认 1s。
	SendAckTimeout time.Duration
	// Logger 可选；为空时使用 slog.Default。
	Logger *slog.Logger
}

// Validate 检查必填字段并填入安全默认值。
func (c *Config) Validate() error {
	c.Addr = strings.TrimSpace(c.Addr)
	c.Nick = strings.TrimSpace(c.Nick)
	if c.Addr == "" {
		return fmt.Errorf("%w: irc addr is required", ErrInvalidConfig)
	}
	if c.Nick == "" {
		return fmt.Errorf("%w: irc nick is required", ErrInvalidConfig)
	}
	if c.EventBufferSize <= 0 {
		c.EventBufferSize = 512
	}
	if c.ReconnectFreq <= 0 {
		c.ReconnectFreq = 2 * time.Second
	}
	if c.SendAckTimeout <= 0 {
		c.SendAckTimeout = time.Second
	}
	return nil
}
