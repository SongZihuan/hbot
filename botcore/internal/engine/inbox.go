package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// defaultMaxInboxAttempts 是未读事件失败重试的默认上限。
const defaultMaxInboxAttempts = 3

// inboxService 管理入站事件的幂等落盘、内存未读集合、待观察队列与内置 inbox__* 工具集。
type inboxService struct {
	// store 是持久化收件箱存储端口。
	store InboxStore
	// maxAttempts 是未读事件失败重试上限，达到后由存储转为 dead。
	maxAttempts int

	// mu 保护内存中的未读集合与待观察队列，支持与工具调用协程并发访问。
	mu sync.Mutex
	// unread 记录已落盘但尚未确认的收件箱事件。
	unread map[int64]InboxRecord
	// pending 暂存尚未随成功思考写入时间线的观察事件。
	pending []InboxRecord
}

// newInboxService 构造 [inboxService]。
func newInboxService(store InboxStore, maxAttempts int) *inboxService {
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxInboxAttempts
	}
	return &inboxService{
		store:       store,
		maxAttempts: maxAttempts,
		unread:      make(map[int64]InboxRecord),
	}
}

// reset 清空内存中的未读与待观察缓存，供新一轮运行重新装载。
func (s *inboxService) reset() {
	s.mu.Lock()
	s.unread = make(map[int64]InboxRecord)
	s.pending = nil
	s.mu.Unlock()
}

// loadUnread 从存储装载遗留未读事件到内存队列。
func (s *inboxService) loadUnread(ctx context.Context) (n int, err error) {
	rows, err := s.store.ListInbox(ctx, InboxUnread, 50)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	for _, r := range rows {
		s.unread[r.ID] = r
		s.pending = append(s.pending, r)
	}
	s.mu.Unlock()
	return len(rows), nil
}

// receive 幂等落盘一条外部观察；若为新事件则加入未读集合与待观察队列。
//
// 返回值：
//   - id：落盘主键。
//   - newly == true：这是新事件，已加入未读与待观察队列。
//   - newly == false：重复事件被忽略。
func (s *inboxService) receive(ctx context.Context, obs Observation) (id int64, newly bool, err error) {
	ts := obs.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	rec := InboxRecord{
		EndpointID: obs.EndpointID,
		EventID:    obs.EventID,
		EventName:  obs.EventName,
		Cursor:     obs.Cursor,
		Text:       obs.Text,
		RawData:    obs.RawData,
		Status:     InboxUnread,
		Timestamp:  ts,
	}
	id, newly, err = s.store.EnqueueInbox(ctx, rec)
	if err != nil || !newly {
		return id, newly, err
	}
	rec.ID = id
	s.mu.Lock()
	s.unread[id] = rec
	s.pending = append(s.pending, rec)
	s.mu.Unlock()
	return id, true, nil
}

// unreadIDs 返回按升序排列的未读收件箱 ID 切片。
func (s *inboxService) unreadIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedIDs(s.unread)
}

// pendingObs 返回当前待观察事件的只读观察切片副本。
func (s *inboxService) pendingObs() []Observation {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	out := make([]Observation, len(s.pending))
	for i, r := range s.pending {
		out[i] = Observation{
			ID:         r.ID,
			EndpointID: r.EndpointID,
			EventID:    r.EventID,
			EventName:  r.EventName,
			Cursor:     r.Cursor,
			Text:       r.Text,
			RawData:    r.RawData,
			Timestamp:  r.Timestamp,
		}
	}
	return out
}

// clearPending 清空已随成功思考落盘的待观察事件。
func (s *inboxService) clearPending() {
	s.mu.Lock()
	s.pending = nil
	s.mu.Unlock()
}

// markRead 持久化确认指定事件并从内存未读集合移除。
func (s *inboxService) markRead(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	if err := s.store.MarkInboxRead(ctx, ids); err != nil {
		return err
	}
	s.mu.Lock()
	for _, id := range ids {
		delete(s.unread, id)
	}
	s.mu.Unlock()
	return nil
}

// recordFailure 为当前全部未读事件记录一次失败次数。
func (s *inboxService) recordFailure(ctx context.Context, errMsg string) error {
	ids := s.unreadIDs()
	if len(ids) == 0 {
		return nil
	}
	return s.store.RecordInboxFailure(ctx, ids, errMsg, s.maxAttempts)
}

// ListTools 返回内置收件箱工具集说明（[ToolInboxMarkRead] 与 [ToolInboxList]）。
func (s *inboxService) ListTools() []ToolSpec {
	return []ToolSpec{
		{
			Name:        ToolInboxMarkRead,
			Description: "Acknowledge one or more delivered inbox events as read by numeric inbox_id.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"event_ids":{"type":"array","items":{"type":"integer"}}},"required":["event_ids"]}`),
		},
		{
			Name:        ToolInboxList,
			Description: "List persisted inbox events (status: unread, read, dead, or empty for all).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","enum":["unread","read","dead"]},"limit":{"type":"integer"}}}`),
		},
	}
}

// Call 执行内置收件箱工具调用。
func (s *inboxService) Call(ctx context.Context, call ToolCall) (ToolResult, error) {
	switch call.Name {
	case ToolInboxMarkRead:
		var args struct {
			EventIDs []int64 `json:"event_ids"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid event_ids JSON: %v", err)), nil
		}
		if err := s.markRead(ctx, args.EventIDs); err != nil {
			return toolErrResult(call, err.Error()), nil
		}
		raw, _ := json.Marshal(map[string]any{"marked_read": args.EventIDs})
		return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}, nil
	case ToolInboxList:
		var args struct {
			Status string `json:"status"`
			Limit  int    `json:"limit"`
		}
		if len(call.Arguments) > 0 {
			if err := json.Unmarshal(call.Arguments, &args); err != nil {
				return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err)), nil
			}
		}
		if args.Limit <= 0 {
			args.Limit = 20
		}
		rows, err := s.store.ListInbox(ctx, InboxStatus(args.Status), args.Limit)
		if err != nil {
			return toolErrResult(call, err.Error()), nil
		}
		raw, _ := json.Marshal(rows)
		return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}, nil
	default:
		return toolErrResult(call, "unknown inbox tool "+call.Name), nil
	}
}

// toolErrResult 构造业务错误工具结果。
func toolErrResult(call ToolCall, msg string) ToolResult {
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}

// sortedIDs 返回升序排列的未读 ID 切片。
func sortedIDs(m map[int64]InboxRecord) []int64 {
	if len(m) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
