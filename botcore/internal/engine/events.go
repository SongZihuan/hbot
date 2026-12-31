package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// 事件名与 eventlog schema 对齐；engine 不能导入 internal/eventlog，因此在此复写稳定字符串。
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
	fieldSource          = "source"
	fieldSender          = "sender"
	fieldCronID          = "cron_id"
	fieldFireAt          = "fire_at"
	fieldSkipped         = "skipped_tool_call_ids"
	// maxEventPayloadBytes 与事件写入器的单条载荷上限一致；engine 不能导入 eventlog。
	maxEventPayloadBytes = 64 * 1024
)

// roundCtxKey 把当前 round_id 放进模型调用上下文，供 guard 重试事件串联。
type roundCtxKey struct{}

// ContextWithRoundID 把 round_id 写入 ctx；id 为空时原样返回。
func ContextWithRoundID(ctx context.Context, id string) context.Context {
	if ctx == nil || id == "" {
		return ctx
	}
	return context.WithValue(ctx, roundCtxKey{}, id)
}

// RoundIDFromContext 读取 [ContextWithRoundID] 写入的 round_id；没有时返回空串。
func RoundIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(roundCtxKey{}).(string)
	return id
}

// EventSink 接收引擎运行事件；实现方必须自行吞掉写入失败，不得影响思考与工具执行。
type EventSink interface {
	Emit(event string, attrs ...slog.Attr)
}

// attachEvents 把事件槽接到时间线、待办、cron 与后台任务，供各节点埋点。
func (e *Engine) attachEvents(sink EventSink) {
	if e == nil {
		return
	}
	e.events = sink
	if e.timeline != nil {
		e.timeline.events = sink
	}
	if e.todo != nil {
		e.todo.events = sink
		e.todo.engine = e
	}
	if e.cron != nil {
		e.cron.engine = e
	}
	if e.jobs != nil {
		e.jobs.engine = e
	}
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
	if e.timeline != nil && e.timeline.lastSystem == system {
		return
	}
	if e.timeline != nil {
		e.timeline.lastSystem = system
	}
	e.emit(eventSystemPrompt, e.roundAttr(), slog.String(fieldContent, system))
}

// emitRoundMessages 记录本轮新增消息与组装上下文所用的消息编号。
//
// 这里只计算增量，不推进游标；游标要等本轮思考成功落盘后再提交，避免失败重试丢掉消息。
func (e *Engine) emitRoundMessages(msgs []Message) {
	added, ids := e.collectRoundMessages(msgs)
	e.emit(eventRoundMessages,
		e.roundAttr(),
		slog.Any(fieldMessages, added),
		slog.Any(fieldMessageIDs, ids),
	)
}

// collectRoundMessages 计算本轮新增消息与所用时间线编号，不修改已记录游标。
func (e *Engine) collectRoundMessages(msgs []Message) ([]Message, []int64) {
	ids := make([]int64, 0, len(msgs))
	var added []Message
	var last int64
	var lastSummary, lastPending string
	if e.timeline != nil {
		last = e.timeline.lastLoggedMsgID
		lastSummary = e.timeline.lastSummary
		lastPending = e.timeline.lastPendingView
	}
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
func (e *Engine) commitRoundMessages(msgs []Message) {
	if e == nil || e.timeline == nil {
		return
	}
	var last int64
	for _, msg := range msgs {
		if msg.ID > last {
			last = msg.ID
		}
	}
	e.timeline.lastLoggedMsgID = last
	e.timeline.lastSummary = ""
	e.timeline.lastPendingView = ""
	for _, msg := range msgs {
		if msg.ID != 0 {
			continue
		}
		if isPendingView(msg) {
			e.timeline.lastPendingView = pendingViewKey(msg.Content)
			continue
		}
		e.timeline.lastSummary = msg.Content
	}
}

// isPendingView 判断消息是否为本轮附带的待办临时视图。
func isPendingView(msg Message) bool {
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
func (e *Engine) emitThink(resp *ThinkResponse, started time.Time) {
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
func (e *Engine) emitToolCall(call ToolCall) {
	e.emit(eventToolCall,
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldArguments, string(call.Arguments)),
	)
}

// emitToolStart 记录工具真正开始执行；被跳过的调用不写这条事件。
func (e *Engine) emitToolStart(call ToolCall) {
	e.emit(eventToolStart,
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
	)
}

// emitToolDone 记录工具结束、可选的超时转后台，以及配对结果。
func (e *Engine) emitToolDone(call ToolCall, res ToolResult, started time.Time) {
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
func (e *Engine) emitToolResult(call ToolCall, res ToolResult) {
	resultAttrs := []slog.Attr{
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldResult, res.Content),
	}
	if res.IsError {
		resultAttrs = append(resultAttrs, slog.String(fieldError, TruncateUTF8(res.Content, maxEventPayloadBytes)))
	}
	e.emit(eventToolResult, resultAttrs...)
}

// backgroundJobID 从转后台回执中取出 job_id；job__status 查询结果不是回执，返回空。
func backgroundJobID(res ToolResult) string {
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
func (m *timelineManager) emitCompact(summary string) {
	if m == nil || m.events == nil {
		return
	}
	m.events.Emit(eventContextCompact, slog.String(fieldSummary, summary))
}
