package engine

// 跨内核与内置工具集共享的协议常量，消除隐式魔术字符串。
const (
	// ToolJobStatus 是查询后台任务状态的内置工具名。
	ToolJobStatus = "job__status"
	// ToolJobCancel 是取消运行中后台任务的内置工具名。
	ToolJobCancel = "job__cancel"
)
