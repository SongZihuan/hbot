package engine

// 跨内核与内置工具集共享的协议常量，消除隐式魔术字符串。
const (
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
