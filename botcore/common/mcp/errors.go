package mcp

import "errors"

// 本包导出的 MCP 契约哨兵错误。
var (
	// ErrNotFound 表示目标端点或工具不存在。
	ErrNotFound = errors.New("mcp: not found")
	// ErrInvalidConfig 表示端点配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = errors.New("mcp: invalid config")
	// ErrToolNotFound 表示请求的限定工具名不在注册表中。
	ErrToolNotFound = errors.Join(ErrNotFound, errors.New("mcp: tool not found"))
)
