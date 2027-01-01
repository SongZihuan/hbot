package engine

import "errors"

// 本包导出的核心引擎哨兵错误。
var (
	// ErrInvalidConfig 表示配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = errors.New("engine: invalid config")
	// ErrAlreadyRunning 表示引擎正在运行中，禁止并发重复启动。
	ErrAlreadyRunning = errors.New("engine: already running")
)
