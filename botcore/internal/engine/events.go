package engine

import (
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

// 事件名与 eventlog schema 对齐；engine 不能导入 eventlog，因此在此复写稳定字符串。
const (
	eventSystemPrompt    = "system_prompt"
	eventContextCompact  = "context_compact"
	eventRoundMessages   = "round_messages"
	eventModelThink      = "model_think"
	eventModelUsage      = "model_usage"
	eventToolCall        = "tool_call"
	eventToolStart       = "tool_start"
	eventToolEnd         = "tool_end"
	eventToolBackground  = "tool_background"
	eventToolResult      = "tool_result"
	eventTodoIn          = "todo_in"
	eventTodoOut         = "todo_out"
	eventCronSchedule    = "cron_schedule"
	eventCronFire        = "cron_fire"
	eventUrgentInterrupt = "urgent_interrupt"
	eventJobStatus       = "job_status"
	fieldRoundID         = "round_id"
	fieldToolCallID      = "tool_call_id"
	fieldJobID           = "job_id"
	fieldContent         = "content"
	fieldReasoning       = "reasoning"
	fieldSummary         = "summary"
	fieldMessages        = "messages"
	fieldMessageIDs      = "message_ids"
	fieldToolName        = "tool_name"
	fieldArguments       = "arguments"
	fieldInputTokens     = "input_tokens"
	fieldOutputTokens    = "output_tokens"
	fieldTotalTokens     = "total_tokens"
	fieldDurationMS      = "duration_ms"
	fieldError           = "error"
	fieldResult          = "result"
	fieldStatus          = "status"
	fieldTodoID          = "todo_id"
	fieldCronID          = "cron_id"
	fieldFireAt          = "fire_at"
	fieldSkipped         = "skipped_tool_call_ids"
	// maxEventPayloadBytes 与事件写入器的单条载荷上限一致；engine 不能导入 eventlog。
	maxEventPayloadBytes = 64 * 1024
)

// roundEventSink 把领域后台协程产生的事件自动附带当前 round_id 后转发给 [Engine]。
type roundEventSink struct {
	// eng 是接收事件的引擎实例。
	eng *Engine
}

// Emit 在 attrs 前补上当前 round_id 并转交给底层事件槽。
func (s roundEventSink) Emit(event string, attrs ...slog.Attr) {
	if s.eng == nil || s.eng.events == nil {
		return
	}
	all := make([]slog.Attr, 0, len(attrs)+1)
	all = append(all, s.eng.roundAttr())
	all = append(all, attrs...)
	s.eng.emit(event, all...)
}

// emit 在事件槽为空时直接返回，保证观测失败不影响主流程。
func (e *Engine) emit(event string, attrs ...slog.Attr) {
	if e == nil || e.events == nil {
		return
	}
	e.events.Emit(event, attrs...)
}

// beginRound 分配本轮 round_id，供同轮模型与工具事件串联。
func (e *Engine) beginRound() string {
	n := atomic.AddUint64(&e.roundSeq, 1)
	id := strconv.FormatUint(n, 10)
	e.roundID.Store(id)
	return id
}

// currentRound 返回当前轮次编号；尚未开始思考时为空。
func (e *Engine) currentRound() string {
	if e == nil {
		return ""
	}
	id, _ := e.roundID.Load().(string)
	return id
}

// roundAttr 构造 round_id 字段；空编号时仍写出空串，便于查询侧统一处理。
func (e *Engine) roundAttr() slog.Attr {
	return slog.String(fieldRoundID, e.currentRound())
}

// emitSystemPrompt 在系统提示词相对上次记录发生变化时写入全文。
func (e *Engine) emitSystemPrompt(system string) {
	if e.lastSystem == system {
		return
	}
	e.lastSystem = system
	e.emit(eventSystemPrompt, e.roundAttr(), slog.String(fieldContent, system))
}

// emitRoundMessages 记录本轮新增消息与组装上下文所用的消息编号。
//
// 这里只计算增量，不推进游标；游标要等本轮思考成功落盘后再提交，避免失败重试丢掉消息。
func (e *Engine) emitRoundMessages(msgs []llmcontract.Message) {
	added, ids := e.collectRoundMessages(msgs)
	e.emit(eventRoundMessages,
		e.roundAttr(),
		slog.Any(fieldMessages, added),
		slog.Any(fieldMessageIDs, ids),
	)
}

// collectRoundMessages 计算本轮新增消息与所用时间线编号，不修改已记录游标。
func (e *Engine) collectRoundMessages(msgs []llmcontract.Message) ([]llmcontract.Message, []int64) {
	ids := make([]int64, 0, len(msgs))
	var added []llmcontract.Message
	last := e.lastLoggedMsgID
	lastSummary := e.lastSummary
	lastPending := e.lastPendingView
	for _, msg := range msgs {
		if msg.ID > 0 {
			ids = append(ids, msg.ID)
		}
		if msg.ID > last {
			added = append(added, msg)
			continue
		}
		if msg.ID != 0 {
			continue
		}
		if isPendingView(msg) {
			if pendingViewKey(msg.Content) != lastPending {
				added = append(added, msg)
			}
			continue
		}
		if msg.Content != lastSummary {
			added = append(added, msg)
		}
	}
	return added, ids
}

// commitRoundMessages 在本轮思考成功后推进已记录的消息游标与临时消息指纹。
func (e *Engine) commitRoundMessages(msgs []llmcontract.Message) {
	if e == nil {
		return
	}
	var last int64
	for _, msg := range msgs {
		if msg.ID > last {
			last = msg.ID
		}
	}
	e.lastLoggedMsgID = last
	e.lastSummary = ""
	e.lastPendingView = ""
	for _, msg := range msgs {
		if msg.ID != 0 {
			continue
		}
		if isPendingView(msg) {
			e.lastPendingView = pendingViewKey(msg.Content)
			continue
		}
		e.lastSummary = msg.Content
	}
}

// isPendingView 判断消息是否为本轮附带的待办临时视图。
func isPendingView(msg llmcontract.Message) bool {
	return strings.Contains(msg.Content, "[Pending Todos:")
}

// pendingViewKey 去掉待办视图里的时钟行，避免秒级时间变化被当成新消息。
func pendingViewKey(content string) string {
	if strings.HasPrefix(content, "[now:") {
		if i := strings.IndexByte(content, '\n'); i >= 0 {
			return content[i+1:]
		}
	}
	return content
}

// emitThink 记录模型思考全文、推理内容、用量与耗时。
func (e *Engine) emitThink(resp *llmcontract.ThinkResponse, started time.Time) {
	if resp == nil {
		return
	}
	e.emit(eventModelThink,
		e.roundAttr(),
		slog.String(fieldContent, resp.Content),
		slog.String(fieldReasoning, resp.Reasoning),
	)
	total := resp.Usage.TotalTokens
	if total == 0 {
		total = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}
	e.emit(eventModelUsage,
		e.roundAttr(),
		slog.Int(fieldInputTokens, resp.Usage.InputTokens),
		slog.Int(fieldOutputTokens, resp.Usage.OutputTokens),
		slog.Int(fieldTotalTokens, total),
		slog.Int64(fieldDurationMS, time.Since(started).Milliseconds()),
	)
}

// emitToolCall 记录模型给出的工具名与完整参数。
func (e *Engine) emitToolCall(call llmcontract.ToolCall) {
	e.emit(eventToolCall,
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldArguments, string(call.Arguments)),
	)
}

// emitToolStart 记录工具真正开始执行；被跳过的调用不写这条事件。
func (e *Engine) emitToolStart(call llmcontract.ToolCall) {
	e.emit(eventToolStart,
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
	)
}

// emitToolDone 记录工具结束、可选的超时转后台，以及配对结果。
func (e *Engine) emitToolDone(call llmcontract.ToolCall, res llmcontract.ToolResult, started time.Time) {
	attrs := []slog.Attr{
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.Int64(fieldDurationMS, time.Since(started).Milliseconds()),
	}
	if jobID := backgroundJobID(res); jobID != "" {
		bg := append([]slog.Attr{}, attrs...)
		bg = append(bg, slog.String(fieldJobID, jobID), slog.String(fieldStatus, "running"))
		e.emit(eventToolBackground, bg...)
	}
	e.emit(eventToolEnd, attrs...)
	e.emitToolResult(call, res)
}

// emitToolResult 记录工具配对结果；失败时附带截断后的 error，避免绕过载荷上限。
func (e *Engine) emitToolResult(call llmcontract.ToolCall, res llmcontract.ToolResult) {
	resultAttrs := []slog.Attr{
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldResult, res.Content),
	}
	if res.IsError {
		resultAttrs = append(resultAttrs, slog.String(fieldError, eventTruncateUTF8(res.Content, maxEventPayloadBytes)))
	}
	e.emit(eventToolResult, resultAttrs...)
}

// eventTruncateUTF8 按 UTF-8 字符边界截断事件载荷；maxBytes <=0 或未超长时原样返回。
func eventTruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n...[truncated]"
}

// backgroundJobID 从转后台回执中取出 job_id；job__status 查询结果不是回执，返回空。
func backgroundJobID(res llmcontract.ToolResult) string {
	var rec struct {
		JobID             string `json:"job_id"`
		Status            string `json:"status"`
		Message           string `json:"message"`
		BackgroundTimeout string `json:"background_timeout"`
	}
	if json.Unmarshal([]byte(res.Content), &rec) != nil {
		return ""
	}
	if rec.Status != "running" || rec.JobID == "" || rec.Message == "" || rec.BackgroundTimeout == "" {
		return ""
	}
	return rec.JobID
}

// emitCompact 记录一次成功写入的上下文压缩摘要。
func (e *Engine) emitCompact(summary string) {
	e.emit(eventContextCompact, slog.String(fieldSummary, summary))
}
