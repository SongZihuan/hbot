package botcore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
	"github.com/SongZihuan/hbot/botcore/internal/store"
)

// todoStoreWithCursor 包装自定义统一待办队列存储，在外部观察入队成功后推进默认 SQLite 存储中的事件游标。
type todoStoreWithCursor struct {
	engine.TodoStore
	// cursors 是保存事件游标的默认 SQLite 存储。
	cursors *store.Store
}

// EnqueueObservation 先写入自定义待办存储，成功后再推进 SQLite 事件游标。
//
// 游标推进失败只影响重启后的重放位置，事件本身已入队，因此不作为入队失败返回。
func (s todoStoreWithCursor) EnqueueObservation(ctx context.Context, obs engine.Observation) (engine.TodoItem, bool, error) {
	item, newly, err := s.TodoStore.EnqueueObservation(ctx, obs)
	if err != nil {
		return item, newly, err
	}
	if obs.Cursor != "" && obs.EventName != "" {
		_ = s.cursors.SaveEventCursor(ctx, engine.CursorRecord{
			EndpointID: obs.EndpointID,
			EventName:  obs.EventName,
			Cursor:     obs.Cursor,
			UpdatedAt:  obs.Timestamp,
		})
	}
	return item, newly, nil
}

// jobStoreWithTodo 在使用自定义 [TodoStore] 时，把 SQLite 持久化后的后台任务事件同步转发到自定义待办存储。
type jobStoreWithTodo struct {
	engine.JobStore
	// todo 是自定义待办存储端口。
	todo engine.TodoStore
}

// jobNoticeForwarder 是 SQLite 存储提供的后台任务通知转发进度记录能力。
type jobNoticeForwarder interface {
	ListUnforwardedJobNotices(ctx context.Context) ([]engine.Job, error)
	MarkJobNoticeForwarded(ctx context.Context, id string) error
}

// forwardJobNotice 把一条后台任务通知幂等写入自定义待办存储，成功后在 SQLite 中标记已转发。
func (s jobStoreWithTodo) forwardJobNotice(ctx context.Context, job engine.Job, notice engine.JobTodoNotice) (bool, error) {
	_, newly, err := s.todo.EnqueueObservation(ctx, engine.Observation{
		EndpointID: "job",
		EventID:    job.ID,
		EventName:  notice.EventName,
		Text:       notice.Title,
		RawData:    notice.Detail,
		Timestamp:  job.FinishedAt,
	})
	if err != nil {
		return false, err
	}
	// 通知已写入自定义待办存储；标记失败不影响本次投递结果，最多导致下次启动再幂等补投一次。
	if fw, ok := s.JobStore.(jobNoticeForwarder); ok {
		_ = fw.MarkJobNoticeForwarded(ctx, job.ID)
	}
	return newly, nil
}

// CompleteJob 在 SQLite 原子更新完成后，若存在新待办通知则同步写入自定义待办存储。
func (s jobStoreWithTodo) CompleteJob(ctx context.Context, in engine.JobCompleteInput) (engine.Job, bool, error) {
	job, newly, err := s.JobStore.CompleteJob(ctx, in)
	if err != nil || !newly || in.Todo == nil {
		return job, newly, err
	}
	forwarded, enqErr := s.forwardJobNotice(ctx, job, *in.Todo)
	if enqErr != nil {
		return job, newly, enqErr
	}
	return job, forwarded, nil
}

// InterruptRunningJobs 在 SQLite 原子标记中断后，把中断事件幂等转发到自定义待办存储。
func (s jobStoreWithTodo) InterruptRunningJobs(ctx context.Context, now time.Time) ([]engine.Job, int, error) {
	jobs, newly, err := s.JobStore.InterruptRunningJobs(ctx, now)
	if err != nil {
		return jobs, newly, err
	}
	for _, job := range jobs {
		if _, enqErr := s.forwardJobNotice(ctx, job, jobNotice(job)); enqErr != nil {
			return jobs, newly, enqErr
		}
	}
	return jobs, newly, nil
}

// SyncJobNotices 在启动时把尚未成功转发到自定义待办存储的终态通知补投一次。
//
// 只补投 SQLite 中标记为未转发的任务，已转发过的通知即使后来被自定义存储办结或删除，也不会再次写入。
func (s jobStoreWithTodo) SyncJobNotices(ctx context.Context) (int, error) {
	fw, ok := s.JobStore.(jobNoticeForwarder)
	if !ok {
		return 0, nil
	}
	jobs, err := fw.ListUnforwardedJobNotices(ctx)
	if err != nil {
		return 0, err
	}
	newlyCount := 0
	for _, job := range jobs {
		newly, enqErr := s.forwardJobNotice(ctx, job, jobNotice(job))
		if enqErr != nil {
			return newlyCount, enqErr
		}
		if newly {
			newlyCount++
		}
	}
	return newlyCount, nil
}

// jobNotice 生成后台任务终态通知的待办内容。
func jobNotice(job engine.Job) engine.JobTodoNotice {
	raw, _ := json.Marshal(map[string]any{
		"job_id":    job.ID,
		"tool_name": job.ToolName,
		"status":    job.Status,
		"is_error":  job.IsError,
		"result":    job.Result,
	})
	return engine.JobTodoNotice{
		EventName: "job." + string(job.Status),
		Title:     fmt.Sprintf("background job %s %s (%s)", job.ID, job.Status, job.ToolName),
		Detail:    raw,
	}
}

// cronStoreWithTodo 在使用自定义 [TodoStore] 时，把 SQLite 触发的定时唤醒事件同步转发到自定义待办存储。
type cronStoreWithTodo struct {
	engine.CronStore
	// todo 是自定义待办存储端口。
	todo engine.TodoStore
}

// cronNoticeForwarder 是 SQLite 存储提供的定时通知转发进度记录能力。
type cronNoticeForwarder interface {
	ListUnforwardedCronNotices(ctx context.Context) ([]engine.CronEntry, error)
	MarkCronNoticeForwarded(ctx context.Context, seq int64) error
}

// legacyClockTodoForwarder 是 SQLite 存储提供的旧 clock 已触发事件补投能力。
type legacyClockTodoForwarder interface {
	ListUnforwardedLegacyClockTodos(ctx context.Context) ([]engine.TodoItem, error)
	MarkLegacyClockTodoForwarded(ctx context.Context, eventID string) error
}

// forwardCronNotice 把一条已触发定时通知幂等写入自定义待办存储，成功后在 SQLite 中标记已转发。
func (s cronStoreWithTodo) forwardCronNotice(ctx context.Context, entry engine.CronEntry) (bool, error) {
	_, newly, err := s.todo.EnqueueObservation(ctx, engine.CronTodoObservation(entry))
	if err != nil {
		return false, err
	}
	// 通知已写入自定义待办存储；标记失败不影响本次投递结果，最多导致下次启动再幂等补投一次。
	if fw, ok := s.CronStore.(cronNoticeForwarder); ok {
		_ = fw.MarkCronNoticeForwarded(ctx, entry.Seq)
	}
	return newly, nil
}

// FireDueCrons 在 SQLite 原子触发后，把尚未转发的定时唤醒事件幂等转发到自定义待办存储。
//
// 转发范围取 SQLite 中全部未转发的已触发条目，而不只是本次新触发的条目：
// 上次转发失败的条目已经是 fired，不会再次出现在本次 Fired 中，必须在后续扫描里补投。
func (s cronStoreWithTodo) FireDueCrons(ctx context.Context, now time.Time) (engine.CronFireResult, error) {
	res, err := s.CronStore.FireDueCrons(ctx, now)
	if err != nil {
		return res, err
	}
	forwarded, fwdErr := s.forwardPendingCronNotices(ctx, res.Fired)
	res.NewlyNotified = forwarded
	return res, fwdErr
}

// forwardPendingCronNotices 转发 SQLite 中尚未标记已转发的已触发定时通知。
//
// 存储不提供转发进度时，退回只转发本次新触发的条目。
func (s cronStoreWithTodo) forwardPendingCronNotices(ctx context.Context, fired []engine.CronEntry) (int, error) {
	entries := fired
	if fw, ok := s.CronStore.(cronNoticeForwarder); ok {
		listed, err := fw.ListUnforwardedCronNotices(ctx)
		if err != nil {
			return 0, err
		}
		entries = listed
	}
	forwarded := 0
	for _, entry := range entries {
		newly, enqErr := s.forwardCronNotice(ctx, entry)
		if enqErr != nil {
			return forwarded, enqErr
		}
		if newly {
			forwarded++
		}
	}
	return forwarded, nil
}

// SyncCronNotices 在启动时把尚未成功转发到自定义待办存储的已触发定时通知补投一次。
//
// 同时补投升级时只写入 SQLite 待办表的旧 clock 已触发事件，避免自定义待办存储看不到它们。
func (s cronStoreWithTodo) SyncCronNotices(ctx context.Context) (int, error) {
	newlyCount, err := s.forwardPendingCronNotices(ctx, nil)
	if err != nil {
		return newlyCount, err
	}
	legacy, legacyErr := s.forwardLegacyClockTodos(ctx)
	return newlyCount + legacy, legacyErr
}

// forwardLegacyClockTodos 把迁移进 SQLite 的旧 clock 待办幂等补投到自定义待办存储，成功后记录转发标记。
func (s cronStoreWithTodo) forwardLegacyClockTodos(ctx context.Context) (int, error) {
	fw, ok := s.CronStore.(legacyClockTodoForwarder)
	if !ok {
		return 0, nil
	}
	items, err := fw.ListUnforwardedLegacyClockTodos(ctx)
	if err != nil {
		return 0, err
	}
	newlyCount := 0
	for _, item := range items {
		_, newly, enqErr := s.todo.EnqueueObservation(ctx, engine.Observation{
			EndpointID: item.Source,
			EventID:    item.EventID,
			EventName:  item.EventName,
			Text:       item.Title,
			RawData:    json.RawMessage(item.Detail),
			Timestamp:  item.CreatedAt,
		})
		if enqErr != nil {
			return newlyCount, enqErr
		}
		// 事件已写入自定义待办存储；标记失败不影响本次投递，最多导致下次启动再幂等补投一次。
		_ = fw.MarkLegacyClockTodoForwarded(ctx, item.EventID)
		if newly {
			newlyCount++
		}
	}
	return newlyCount, nil
}
