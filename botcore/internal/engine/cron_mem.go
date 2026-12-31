package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// memCronStore 是基于内存的 [CronStore] 默认回退实现，供未提供 SQLite [CronStore] 的测试或自定义存储使用。
type memCronStore struct {
	// todo 是用于投递到点事件的统一待办队列端口。
	todo TodoStore
	// mu 保护 nextSeq 与 entries。
	mu sync.Mutex
	// nextSeq 是定时条目自增序号。
	nextSeq int64
	// entries 保存全部定时条目（含 pending、fired 与 cancelled）。
	entries []*CronEntry
}

// newMemCronStore 构造内存版 [CronStore]。
func newMemCronStore(todo TodoStore) *memCronStore {
	return &memCronStore{todo: todo}
}

// ScheduleCron 在内存中创建或更新同 ID 的 pending 定时条目。
func (s *memCronStore) ScheduleCron(_ context.Context, in CronScheduleInput) (CronEntry, error) {
	if in.FireAt.IsZero() {
		return CronEntry{}, errors.New("fire_at is required")
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	fireAt := in.FireAt.UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(in.ID)
	if id != "" {
		for _, e := range s.entries {
			if e.ID == id && e.Status == CronPending {
				e.FireAt = fireAt
				e.Reason = in.Reason
				e.Payload = append([]byte(nil), in.Payload...)
				e.TodoID = in.TodoID
				e.UpdatedAt = now
				return cloneCronEntry(e), nil
			}
		}
	} else {
		id = s.nextIDLocked()
	}
	s.nextSeq++
	entry := &CronEntry{
		Seq:       s.nextSeq,
		ID:        id,
		FireAt:    fireAt,
		Reason:    in.Reason,
		Payload:   append([]byte(nil), in.Payload...),
		TodoID:    in.TodoID,
		Status:    CronPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.entries = append(s.entries, entry)
	return cloneCronEntry(entry), nil
}

// nextIDLocked 生成与当前 pending 条目不冲突的 C<n> 编号（调用方须持有 s.mu）。
func (s *memCronStore) nextIDLocked() string {
	n := s.nextSeq + 1
	for {
		id := fmt.Sprintf("C%d", n)
		conflict := false
		for _, e := range s.entries {
			if e.ID == id && e.Status == CronPending {
				conflict = true
				break
			}
		}
		if !conflict {
			return id
		}
		n++
	}
}

// CancelCron 取消指定 ID 的 pending 定时条目。
func (s *memCronStore) CancelCron(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	for _, e := range s.entries {
		if e.ID == id && e.Status == CronPending {
			e.Status = CronCancelled
			e.UpdatedAt = now
			return true, nil
		}
	}
	return false, nil
}

// CancelCronsByTodo 取消绑定到 todoID（或其确定性推迟 ID）的全部 pending 定时条目。
func (s *memCronStore) CancelCronsByTodo(_ context.Context, todoID string) (int, error) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return 0, nil
	}
	deferID := deferCronID(todoID)
	now := time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, e := range s.entries {
		if e.Status == CronPending && (e.TodoID == todoID || e.ID == deferID) {
			e.Status = CronCancelled
			e.UpdatedAt = now
			count++
		}
	}
	return count, nil
}

// ListCrons 按 FireAt 升序、Seq 升序返回定时条目；status 为空时返回全部状态。
func (s *memCronStore) ListCrons(_ context.Context, status CronStatus) ([]CronEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []CronEntry
	for _, e := range s.entries {
		if status == "" || e.Status == status {
			out = append(out, cloneCronEntry(e))
		}
	}
	sortCronEntries(out)
	return out, nil
}

// FireDueCrons 扫描并触发所有到点的 pending 条目，先成功入队再标记 fired 避免投递失败丢条目。
func (s *memCronStore) FireDueCrons(ctx context.Context, now time.Time) (CronFireResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	s.mu.Lock()
	var due []CronEntry
	for _, e := range s.entries {
		if e.Status == CronPending && !e.FireAt.After(now) {
			cp := cloneCronEntry(e)
			cp.FiredAt = now
			due = append(due, cp)
		}
	}
	s.mu.Unlock()
	sortCronEntries(due)

	var res CronFireResult
	for _, candidate := range due {
		if s.todo != nil {
			_, newly, err := s.todo.EnqueueObservation(ctx, CronTodoObservation(candidate))
			if err != nil {
				return res, err
			}
			if newly {
				res.NewlyNotified++
			}
		}
		if fired, ok := s.markFiredLocked(candidate.Seq, now); ok {
			res.Fired = append(res.Fired, fired)
		}
	}
	res.NextFireAt = s.earliestPendingFireAtLocked()
	return res, nil
}

// markFiredLocked 在锁内把指定序号的 pending 定时条目置为 fired。
func (s *memCronStore) markFiredLocked(seq int64, now time.Time) (CronEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if e.Seq == seq && e.Status == CronPending {
			e.Status = CronFired
			e.FiredAt = now
			e.UpdatedAt = now
			return cloneCronEntry(e), true
		}
	}
	return CronEntry{}, false
}

// earliestPendingFireAtLocked 在锁内返回剩余 pending 条目中最早的触发时间。
func (s *memCronStore) earliestPendingFireAtLocked() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next time.Time
	for _, e := range s.entries {
		if e.Status == CronPending && (next.IsZero() || e.FireAt.Before(next)) {
			next = e.FireAt
		}
	}
	return next
}

// cloneCronEntry 深拷贝单条定时记录（含 Payload），防止外部修改内部切片。
func cloneCronEntry(e *CronEntry) CronEntry {
	cp := *e
	if e.Payload != nil {
		cp.Payload = append(make([]byte, 0, len(e.Payload)), e.Payload...)
	}
	return cp
}

// sortCronEntries 按触发时间升序、序号升序排列定时记录。
func sortCronEntries(items []CronEntry) {
	sort.Slice(items, func(i, j int) bool {
		if !items[i].FireAt.Equal(items[j].FireAt) {
			return items[i].FireAt.Before(items[j].FireAt)
		}
		return items[i].Seq < items[j].Seq
	})
}
