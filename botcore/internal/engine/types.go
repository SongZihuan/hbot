package engine

// 跨内核与内置工具集共享的协议常量，消除隐式魔术字符串。
const (
	// ToolMemoryRead 是读取一篇或多篇记忆文档的内置工具名。
	ToolMemoryRead = "memory__read"
	// ToolMemoryWrite 是创建或覆盖记忆文档的内置工具名。
	ToolMemoryWrite = "memory__write"
	// ToolMemoryEdit 是精确替换记忆文档片段的内置工具名。
	ToolMemoryEdit = "memory__edit"
	// ToolMemoryAppend 是向记忆文档末尾追加内容的内置工具名。
	ToolMemoryAppend = "memory__append"
	// ToolMemorySearch 是按关键词检索记忆文档的内置工具名。
	ToolMemorySearch = "memory__search"
	// ToolMemoryList 是列出所有记忆文档名的内置工具名。
	ToolMemoryList = "memory__list"
	// ToolMemoryDelete 是删除指定记忆文档的内置工具名。
	ToolMemoryDelete = "memory__delete"
	// ToolTodoCreate 是创建待办条目的内置工具名。
	ToolTodoCreate = "todo__create"
	// ToolTodoUpdate 是更新待办条目的内置工具名。
	ToolTodoUpdate = "todo__update"
	// ToolTodoComplete 是将待办标记为办完的内置工具名。
	ToolTodoComplete = "todo__complete"
	// ToolTodoAbandon 是将待办标记为放弃的内置工具名。
	ToolTodoAbandon = "todo__abandon"
	// ToolTodoDefer 是将待办推迟到定时唤醒的内置工具名。
	ToolTodoDefer = "todo__defer"
	// ToolTodoList 是查询待办列表的内置工具名。
	ToolTodoList = "todo__list"
	// ToolJobStatus 是查询后台任务状态的内置工具名。
	ToolJobStatus = "job__status"
	// ToolJobCancel 是取消运行中后台任务的内置工具名。
	ToolJobCancel = "job__cancel"
	// ToolCronNow 是返回当前时间的内置工具名。
	ToolCronNow = "cron__now"
	// ToolCronSchedule 是预约未来定时唤醒的内置工具名。
	ToolCronSchedule = "cron__schedule"
	// ToolCronCancel 是取消未触发定时唤醒的内置工具名。
	ToolCronCancel = "cron__cancel"
	// ToolCronList 是查询定时唤醒列表的内置工具名。
	ToolCronList = "cron__list"
)
