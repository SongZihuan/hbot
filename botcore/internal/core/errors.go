package core

import "errors"

var (
	// ErrNotFound 表示请求的资源、工具、检查点或记录不存在。
	ErrNotFound = errors.New("botcore: not found")
	// ErrInvalidConfig 表示配置结构未通过校验。
	ErrInvalidConfig = errors.New("botcore: invalid config")
	// ErrBudgetExceeded 表示推理循环超出步数、Token 或时间预算。
	ErrBudgetExceeded = errors.New("botcore: budget exceeded")
	// ErrUnsupported 表示当前构建或端点不支持该提供方或能力。
	ErrUnsupported = errors.New("botcore: unsupported")
	// ErrClosed 表示在已关闭的实例或传输上执行了操作。
	ErrClosed = errors.New("botcore: closed")
)
