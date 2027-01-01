package botcore

import (
	"log/slog"
	"strings"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	"github.com/SongZihuan/hbot/botcore/eventlog"
)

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
