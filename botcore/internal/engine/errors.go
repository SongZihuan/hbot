package engine

import "errors"

// 本包统一导出的核心哨兵错误，由外部适配器直接复用并由根包原样暴露。
var (
	// ErrNotFound 表示目标资源、端点或工具不存在。
	ErrNotFound = errors.New("botcore: not found")
	// ErrInvalidConfig 表示配置缺少必填项、脚本非法或取值不符合约束。
	ErrInvalidConfig = errors.New("botcore: invalid config")
	// ErrBudgetExceeded 表示带外模型调用频率或 Token 窗口预算已耗尽。
	ErrBudgetExceeded = errors.New("botcore: budget exceeded")
	// ErrUnsupported 表示请求的功能或协议模式不受支持。
	ErrUnsupported = errors.New("botcore: unsupported")
	// ErrAlreadyRunning 表示引擎正在运行中，禁止并发重复启动。
	ErrAlreadyRunning = errors.New("botcore: already running")
)
