package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// memJobStore 是基于内存的 [storecontract.JobStore] 默认回退实现，供未提供 SQLite [storecontract.JobStore] 的测试或自定义存储使用。
type memJobStore struct {
	// todo 是用于投递后台任务完成与中断事件的统一待办队列端口。
	todo storecontract.TodoStore
	// mu 保护 nextSeq、jobs 与 order。
	mu sync.Mutex
	// nextSeq 是后台任务自增序号。
	nextSeq int64
	// jobs 按任务 ID 保存后台任务记录。
	jobs map[string]storecontract.Job
	// order 按创建顺序保存任务 ID。
	order []string
}

// newMemJobStore 构造内存版 [storecontract.JobStore]。
func newMemJobStore(todo storecontract.TodoStore) *memJobStore {
	return &memJobStore{
		todo: todo,
		jobs: make(map[string]storecontract.Job),
	}
}

// CreateJob 在内存中创建一条 [storecontract.JobRunning] 记录。
func (s *memJobStore) CreateJob(_ context.Context, in storecontract.JobCreateInput) (storecontract.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.nextSeq++
	id := fmt.Sprintf("J%d", s.nextSeq)
	job := storecontract.Job{
		ID:                  id,
		ToolCallID:          in.ToolCallID,
		ToolName:            in.ToolName,
		Arguments:           in.Arguments,
		Status:              storecontract.JobRunning,
		ForegroundTimeout:   in.ForegroundTimeout,
		BackgroundTimeout:   in.BackgroundTimeout,
		CreatedAt:           now.UTC(),
		StartedBackgroundAt: now.UTC(),
		UpdatedAt:           now.UTC(),
	}
	s.jobs[id] = job
	s.order = append(s.order, id)
	return job, nil
}

// GetJob 按 ID 查询单条后台任务。
func (s *memJobStore) GetJob(_ context.Context, id string) (storecontract.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return storecontract.Job{}, fmt.Errorf("%w: job %q", storecontract.ErrNotFound, id)
	}
	return job, nil
}

// ListJobs 按创建顺序返回后台任务；status 为空时返回全部状态。
func (s *memJobStore) ListJobs(_ context.Context, status storecontract.JobStatus) ([]storecontract.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []storecontract.Job
	for _, id := range s.order {
		j := s.jobs[id]
		if status == "" || j.Status == status {
			out = append(out, j)
		}
	}
	return out, nil
}

// CompleteJob 将运行中任务更新为终态，并在指定 Todo 时写入统一待办队列。
func (s *memJobStore) CompleteJob(ctx context.Context, in storecontract.JobCompleteInput) (storecontract.Job, bool, error) {
	s.mu.Lock()
	job, ok := s.jobs[in.ID]
	if !ok {
		s.mu.Unlock()
		return storecontract.Job{}, false, fmt.Errorf("%w: job %q", storecontract.ErrNotFound, in.ID)
	}
	if job.Status != storecontract.JobRunning {
		s.mu.Unlock()
		return job, false, nil
	}
	now := in.FinishedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	job.Status = in.Status
	job.Result = in.Result
	job.IsError = in.IsError
	job.FinishedAt = now.UTC()
	job.UpdatedAt = now.UTC()
	s.jobs[in.ID] = job
	s.mu.Unlock()

	if in.Todo == nil || s.todo == nil {
		return job, false, nil
	}
	_, newly, err := s.todo.EnqueueObservation(ctx, storecontract.ObservationRecord{
		EndpointID: jobSource,
		EventID:    job.ID,
		EventName:  in.Todo.EventName,
		Text:       in.Todo.Title,
		RawData:    in.Todo.Detail,
		Timestamp:  now.UTC(),
	})
	if err != nil {
		return job, false, err
	}
	return job, newly, nil
}

// InterruptRunningJobs 把全部运行中任务标记为 [storecontract.JobInterrupted] 并写入中断待办事件。
func (s *memJobStore) InterruptRunningJobs(ctx context.Context, now time.Time) ([]storecontract.Job, int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	var interrupted []storecontract.Job
	for _, id := range s.order {
		j := s.jobs[id]
		if j.Status != storecontract.JobRunning {
			continue
		}
		j.Status = storecontract.JobInterrupted
		j.Result = formatInterruptedResult(j)
		j.IsError = true
		j.FinishedAt = now.UTC()
		j.UpdatedAt = now.UTC()
		s.jobs[id] = j
		interrupted = append(interrupted, j)
	}
	s.mu.Unlock()

	newlyCount := 0
	for _, j := range interrupted {
		if s.todo == nil {
			continue
		}
		notice := jobTodoNotice(j)
		_, newly, err := s.todo.EnqueueObservation(ctx, storecontract.ObservationRecord{
			EndpointID: jobSource,
			EventID:    j.ID,
			EventName:  notice.EventName,
			Text:       notice.Title,
			RawData:    notice.Detail,
			Timestamp:  now.UTC(),
		})
		if err != nil {
			return interrupted, newlyCount, err
		}
		if newly {
			newlyCount++
		}
	}
	return interrupted, newlyCount, nil
}
