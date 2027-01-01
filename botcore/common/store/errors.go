package store

import "errors"

// 本包导出的存储契约哨兵错误。
var (
	// ErrNotFound 表示目标记录不存在。
	ErrNotFound = errors.New("store: not found")
	// ErrInvalidConfig 表示存储配置缺少必填项或取值不符合约束。
	ErrInvalidConfig = errors.New("store: invalid config")
)
