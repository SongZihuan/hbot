package botcore

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
	"github.com/SongZihuan/hbot/botcore/eventlog"
)

// eventLogSink 把 [eventlog.Logger] 适配为 [llmcontract.EventSink]。
type eventLogSink struct {
	// lg 是底层事件日志；为空时 Emit 直接返回。
	lg *eventlog.Logger
}

// Emit 把运行事件转交给事件日志；日志为空时忽略。
func (s eventLogSink) Emit(event string, attrs ...slog.Attr) {
	if s.lg == nil {
		return
	}
	s.lg.Emit(event, attrs...)
}

// roundEventSink 把领域后台协程产生的事件自动附带当前 round_id 后转发给 [runner]。
type roundEventSink struct {
	// r 是接收事件的主循环运行时。
	r *runner
}

// Emit 在 attrs 前补上当前 round_id 并转交给底层事件槽。
func (s roundEventSink) Emit(event string, attrs ...slog.Attr) {
	if s.r == nil || s.r.events == nil {
		return
	}
	all := make([]slog.Attr, 0, len(attrs)+1)
	all = append(all, s.r.roundAttr())
	all = append(all, attrs...)
	s.r.emit(event, all...)
}

// emit 在事件槽为空时直接返回，保证观测失败不影响主流程。
func (r *runner) emit(event string, attrs ...slog.Attr) {
	if r == nil || r.events == nil {
		return
	}
	r.events.Emit(event, attrs...)
}

// beginRound 分配本轮 round_id，供同轮模型与工具事件串联。
func (r *runner) beginRound() string {
	n := atomic.AddUint64(&r.roundSeq, 1)
	id := strconv.FormatUint(n, 10)
	r.roundID.Store(id)
	return id
}

// currentRound 返回当前轮次编号；尚未开始思考时为空。
func (r *runner) currentRound() string {
	if r == nil {
		return ""
	}
	id, _ := r.roundID.Load().(string)
	return id
}

// roundAttr 构造 round_id 字段；空编号时仍写出空串，便于查询侧统一处理。
func (r *runner) roundAttr() slog.Attr {
	return slog.String(eventlog.FieldRoundID, r.currentRound())
}

// emitSystemPrompt 在系统提示词相对上次记录发生变化时写入全文。
func (r *runner) emitSystemPrompt(system string) {
	if r.lastSystem == system {
		return
	}
	r.lastSystem = system
	r.emit(eventlog.EventSystemPrompt, r.roundAttr(), slog.String(eventlog.FieldContent, system))
}

// emitRoundMessages 记录本轮新增消息与组装上下文所用的消息编号。
//
// 这里只计算增量，不推进游标；游标要等本轮思考成功落盘后再提交，避免失败重试丢掉消息。
func (r *runner) emitRoundMessages(msgs []llmcontract.Message) {
	added, ids := r.collectRoundMessages(msgs)
	r.emit(eventlog.EventRoundMessages,
		r.roundAttr(),
		slog.Any(eventlog.FieldMessages, added),
		slog.Any(eventlog.FieldMessageIDs, ids),
	)
}

// collectRoundMessages 计算本轮新增消息与所用时间线编号，不修改已记录游标。
func (r *runner) collectRoundMessages(msgs []llmcontract.Message) ([]llmcontract.Message, []int64) {
	ids := make([]int64, 0, len(msgs))
	var added []llmcontract.Message
	last := r.lastLoggedMsgID
	lastSummary := r.lastSummary
	lastPending := r.lastPendingView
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
func (r *runner) commitRoundMessages(msgs []llmcontract.Message) {
	if r == nil {
		return
	}
	var last int64
	for _, msg := range msgs {
		if msg.ID > last {
			last = msg.ID
		}
	}
	r.lastLoggedMsgID = last
	r.lastSummary = ""
	r.lastPendingView = ""
	for _, msg := range msgs {
		if msg.ID != 0 {
			continue
		}
		if isPendingView(msg) {
			r.lastPendingView = pendingViewKey(msg.Content)
			continue
		}
		r.lastSummary = msg.Content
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
func (r *runner) emitThink(resp *llmcontract.ThinkResponse, started time.Time) {
	if resp == nil {
		return
	}
	r.emit(eventlog.EventModelThink,
		r.roundAttr(),
		slog.String(eventlog.FieldContent, resp.Content),
		slog.String(eventlog.FieldReasoning, resp.Reasoning),
	)
	total := resp.Usage.TotalTokens
	if total == 0 {
		total = resp.Usage.InputTokens + resp.Usage.OutputTokens
	}
	r.emit(eventlog.EventModelUsage,
		r.roundAttr(),
		slog.Int(eventlog.FieldInputTokens, resp.Usage.InputTokens),
		slog.Int(eventlog.FieldOutputTokens, resp.Usage.OutputTokens),
		slog.Int(eventlog.FieldTotalTokens, total),
		slog.Int64(eventlog.FieldDurationMS, time.Since(started).Milliseconds()),
	)
}

// emitToolCall 记录模型给出的工具名与完整参数。
func (r *runner) emitToolCall(call llmcontract.ToolCall) {
	r.emit(eventlog.EventToolCall,
		r.roundAttr(),
		slog.String(eventlog.FieldToolCallID, call.ID),
		slog.String(eventlog.FieldToolName, call.Name),
		slog.String(eventlog.FieldArguments, string(call.Arguments)),
	)
}

// emitToolStart 记录工具真正开始执行；被跳过的调用不写这条事件。
func (r *runner) emitToolStart(call llmcontract.ToolCall) {
	r.emit(eventlog.EventToolStart,
		r.roundAttr(),
		slog.String(eventlog.FieldToolCallID, call.ID),
		slog.String(eventlog.FieldToolName, call.Name),
	)
}

// emitToolDone 记录工具结束、可选的超时转后台，以及配对结果。
func (r *runner) emitToolDone(call llmcontract.ToolCall, res llmcontract.ToolResult, started time.Time) {
	attrs := []slog.Attr{
		r.roundAttr(),
		slog.String(eventlog.FieldToolCallID, call.ID),
		slog.String(eventlog.FieldToolName, call.Name),
		slog.Int64(eventlog.FieldDurationMS, time.Since(started).Milliseconds()),
	}
	if jobID := backgroundJobID(res); jobID != "" {
		bg := append([]slog.Attr{}, attrs...)
		bg = append(bg, slog.String(eventlog.FieldJobID, jobID), slog.String(eventlog.FieldStatus, "running"))
		r.emit(eventlog.EventToolBackground, bg...)
	}
	r.emit(eventlog.EventToolEnd, attrs...)
	r.emitToolResult(call, res)
}

// emitToolResult 记录工具配对结果；失败时附带截断后的 error，避免绕过载荷上限。
func (r *runner) emitToolResult(call llmcontract.ToolCall, res llmcontract.ToolResult) {
	resultAttrs := []slog.Attr{
		r.roundAttr(),
		slog.String(eventlog.FieldToolCallID, call.ID),
		slog.String(eventlog.FieldToolName, call.Name),
		slog.String(eventlog.FieldResult, res.Content),
	}
	if res.IsError {
		resultAttrs = append(resultAttrs, slog.String(eventlog.FieldError, eventTruncateUTF8(res.Content, eventlog.MaxPayloadBytes)))
	}
	r.emit(eventlog.EventToolResult, resultAttrs...)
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
func (r *runner) emitCompact(summary string) {
	r.emit(eventlog.EventContextCompact, slog.String(eventlog.FieldSummary, summary))
}

// emitTodo 记录待办进入或离开队列。
func (r *runner) emitTodo(event string, item storecontract.TodoItem) {
	r.emit(event,
		r.roundAttr(),
		slog.String(eventlog.FieldTodoID, item.ID),
		slog.String(eventlog.FieldStatus, string(item.Status)),
		slog.String(eventlog.FieldContent, item.Title),
	)
}

// loadPending 读取当前 pending 待办，并把尚未记录过的条目写成 todo_in。
func (r *runner) loadPending(ctx context.Context) ([]storecontract.TodoItem, error) {
	pending, err := r.todo.ListPending(ctx)
	if err != nil {
		return nil, err
	}
	r.notePendingTodos(pending)
	return pending, nil
}

// notePendingTodos 把尚未记录过的 pending 待办写成 todo_in。
func (r *runner) notePendingTodos(items []storecontract.TodoItem) {
	if r == nil {
		return
	}
	r.todoSeenMu.Lock()
	defer r.todoSeenMu.Unlock()
	if r.todoSeen == nil {
		r.todoSeen = make(map[string]struct{})
	}
	for _, item := range items {
		if item.ID == "" {
			continue
		}
		if _, ok := r.todoSeen[item.ID]; ok {
			continue
		}
		r.todoSeen[item.ID] = struct{}{}
		r.emitTodo(eventlog.EventTodoIn, item)
	}
}

// emitCron 记录 cron 安排或触发。
func (r *runner) emitCron(event string, entry storecontract.CronEntry) {
	r.emit(event,
		r.roundAttr(),
		slog.String(eventlog.FieldCronID, entry.ID),
		slog.String(eventlog.FieldTodoID, entry.TodoID),
		slog.String(eventlog.FieldStatus, string(entry.Status)),
		slog.String(eventlog.FieldFireAt, entry.FireAt.UTC().Format(time.RFC3339Nano)),
		slog.String(eventlog.FieldContent, entry.Reason),
	)
}

// emitUrgent 记录突发打断及因此跳过的工具调用编号。
func (r *runner) emitUrgent(skipped []string) {
	if skipped == nil {
		skipped = []string{}
	}
	r.emit(eventlog.EventUrgentInterrupt,
		r.roundAttr(),
		slog.Any(eventlog.FieldSkippedToolCallIDs, skipped),
	)
}

// emitJob 记录后台任务状态变化。
func (r *runner) emitJob(j storecontract.Job) {
	r.emit(eventlog.EventJobStatus,
		r.roundAttr(),
		slog.String(eventlog.FieldJobID, j.ID),
		slog.String(eventlog.FieldToolCallID, j.ToolCallID),
		slog.String(eventlog.FieldToolName, j.ToolName),
		slog.String(eventlog.FieldStatus, string(j.Status)),
	)
}
