package eventlog

// 事件文件目录名与单条载荷上限。分析侧直接读 JSONL，不提供自定义查看命令。
const (
	// DirName 是轻状态包下存放按天 JSONL 的目录名。
	DirName = "events"
	// MaxPayloadBytes 是单条字符串载荷上限；超出时截断并记录原始字节长度。
	MaxPayloadBytes = 64 * 1024
	// DefaultRetainDays 是未配置保留天数时的默认值。
	DefaultRetainDays = 30
	// Redacted 是脱敏后写入的占位符。
	Redacted = "[REDACTED]"
	// minSecretLen 忽略过短密钥，避免把普通短词整段替换掉。
	minSecretLen = 8
)

// 公共字段：每条事件都带 time、bot_id、event；关联编号按需出现。
const (
	// FieldTime 是事件时间，RFC3339Nano UTC。
	FieldTime = "time"
	// FieldBotID 是产生该事件的 Bot 标识。
	FieldBotID = "bot_id"
	// FieldEvent 是事件类型名。
	FieldEvent = "event"
	// FieldRoundID 串联同一轮思考与工具执行。
	FieldRoundID = "round_id"
	// FieldToolCallID 串联同一次工具调用的开始、结果与后台任务。
	FieldToolCallID = "tool_call_id"
	// FieldTodoID 关联统一待办队列条目。
	FieldTodoID = "todo_id"
	// FieldCronID 关联定时唤醒条目。
	FieldCronID = "cron_id"
	// FieldJobID 关联后台任务。
	FieldJobID = "job_id"
)

// 载荷字段：供第二个 PR 埋点复用，保证 jq / DuckDB 查询字段名稳定。
const (
	// FieldContent 是提示词、思考正文、摘要或工具结果文本。
	FieldContent = "content"
	// FieldReasoning 是模型推理内容全文。
	FieldReasoning = "reasoning"
	// FieldSummary 是上下文压缩后的滚动摘要。
	FieldSummary = "summary"
	// FieldMessages 是本轮新增消息列表。
	FieldMessages = "messages"
	// FieldMessageIDs 是本轮组装上下文所用的时间线消息编号。
	FieldMessageIDs = "message_ids"
	// FieldToolName 是工具限定名。
	FieldToolName = "tool_name"
	// FieldArguments 是工具调用的完整参数 JSON 文本。
	FieldArguments = "arguments"
	// FieldInputTokens 是本次模型调用的输入 Token 数。
	FieldInputTokens = "input_tokens"
	// FieldOutputTokens 是本次模型调用的输出 Token 数。
	FieldOutputTokens = "output_tokens"
	// FieldTotalTokens 是本次模型调用的 Token 总计。
	FieldTotalTokens = "total_tokens"
	// FieldDurationMS 是本步骤耗时，单位毫秒。
	FieldDurationMS = "duration_ms"
	// FieldAttempt 是重试序号，从 1 开始。
	FieldAttempt = "attempt"
	// FieldError 是失败原因文本。
	FieldError = "error"
	// FieldResult 是工具返回文本；超长时为截断后的内容。
	FieldResult = "result"
	// FieldResultBytes 是截断前的原始字节长度。
	FieldResultBytes = "result_bytes"
	// FieldTruncated 标记载荷是否因超过 [MaxPayloadBytes] 被截断。
	FieldTruncated = "truncated"
	// FieldStatus 是待办、定时或后台任务的状态。
	FieldStatus = "status"
	// FieldSkippedToolCallIDs 是突发打断时尚未执行、已被跳过的工具调用编号。
	FieldSkippedToolCallIDs = "skipped_tool_call_ids"
	// FieldFireAt 是定时唤醒的计划触发时间。
	FieldFireAt = "fire_at"
	// FieldSource 是待办来源，通常为 MCP endpoint ID，例如 telegram 或 irc。
	FieldSource = "source"
	// FieldSender 是外部消息发送人，例如 IRC nick 或 Telegram username。
	FieldSender = "sender"
)

// 事件类型：第二个 PR 按这些名字埋点，本包只保证写入格式稳定。
const (
	// EventSystemPrompt 在系统提示词变化时记录全文。
	EventSystemPrompt = "system_prompt"
	// EventContextCompact 记录一次上下文压缩摘要。
	EventContextCompact = "context_compact"
	// EventRoundMessages 记录每轮新增消息与所用消息编号。
	EventRoundMessages = "round_messages"
	// EventModelThink 记录模型思考全文与推理内容。
	EventModelThink = "model_think"
	// EventModelUsage 记录 token 用量与耗时。
	EventModelUsage = "model_usage"
	// EventModelRetry 记录模型调用重试。
	EventModelRetry = "model_retry"
	// EventToolCall 记录工具调用名与完整参数。
	EventToolCall = "tool_call"
	// EventToolStart 记录工具开始执行。
	EventToolStart = "tool_start"
	// EventToolEnd 记录工具结束执行。
	EventToolEnd = "tool_end"
	// EventToolBackground 记录前台超时后转入后台。
	EventToolBackground = "tool_background"
	// EventToolResult 记录工具结果；超过 [MaxPayloadBytes] 时截断。
	EventToolResult = "tool_result"
	// EventTodoIn 记录待办进入队列。
	EventTodoIn = "todo_in"
	// EventTodoOut 记录待办离开队列。
	EventTodoOut = "todo_out"
	// EventCronSchedule 记录 cron 安排。
	EventCronSchedule = "cron_schedule"
	// EventCronFire 记录 cron 触发。
	EventCronFire = "cron_fire"
	// EventUrgentInterrupt 记录突发打断及被跳过的工具。
	EventUrgentInterrupt = "urgent_interrupt"
	// EventJobStatus 记录后台任务状态变化。
	EventJobStatus = "job_status"
)
