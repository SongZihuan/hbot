package llm

import "errors"

// 本包导出的模型契约哨兵错误。
var (
	// ErrInvalidConfig 表示模型适配器配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = errors.New("llm: invalid config")
	// ErrUnsupported 表示请求的模型提供方或协议模式不受支持。
	ErrUnsupported = errors.New("llm: unsupported")
)
