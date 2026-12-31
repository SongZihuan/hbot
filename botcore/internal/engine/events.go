package engine

import (
	"encoding/json"
	"log/slog"
	"strconv"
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
)

// EventSink 接收引擎运行事件；实现方必须自行吞掉写入失败，不得影响思考与工具执行。
type EventSink interface {
	Emit(event string, attrs ...slog.Attr)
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
func (e *Engine) emitRoundMessages(msgs []Message) {
	ids := make([]int64, 0, len(msgs))
	var added []Message
	var last int64
	if e.timeline != nil {
		last = e.timeline.lastLoggedMsgID
	}
	for _, msg := range msgs {
		if msg.ID > 0 {
			ids = append(ids, msg.ID)
		}
		if msg.ID == 0 || msg.ID > last {
			added = append(added, msg)
		}
		if msg.ID > last {
			last = msg.ID
		}
	}
	if e.timeline != nil {
		e.timeline.lastLoggedMsgID = last
	}
	e.emit(eventRoundMessages,
		e.roundAttr(),
		slog.Any(fieldMessages, added),
		slog.Any(fieldMessageIDs, ids),
	)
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

// emitToolCall 记录模型给出的工具名与完整参数，并标记开始执行。
func (e *Engine) emitToolCall(call ToolCall) {
	e.emit(eventToolCall,
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldArguments, string(call.Arguments)),
	)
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
	resultAttrs := []slog.Attr{
		e.roundAttr(),
		slog.String(fieldToolCallID, call.ID),
		slog.String(fieldToolName, call.Name),
		slog.String(fieldResult, res.Content),
	}
	if res.IsError {
		resultAttrs = append(resultAttrs, slog.String(fieldError, res.Content))
	}
	e.emit(eventToolResult, resultAttrs...)
}

// backgroundJobID 从转后台回执中取出 job_id；不是 running 回执时返回空。
func backgroundJobID(res ToolResult) string {
	var rec struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(res.Content), &rec) != nil {
		return ""
	}
	if rec.Status != "running" || rec.JobID == "" {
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
