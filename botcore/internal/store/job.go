package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// jobSource 是后台任务事件写入统一待办队列时的 source 标识。
const jobSource = "job"

// CreateJob 在事务内生成递增 J<n> 编号并持久化一条 [engine.JobRunning] 记录。
func (s *Store) CreateJob(ctx context.Context, in engine.JobCreateInput) (engine.Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return engine.Job{}, fmt.Errorf("store: begin create job tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var maxSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM background_jobs`).Scan(&maxSeq); err != nil {
		return engine.Job{}, fmt.Errorf("store: query max job seq: %w", err)
	}
	id := fmt.Sprintf("J%d", maxSeq+1)
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowStr := now.Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO background_jobs
		 (id, tool_call_id, tool_name, arguments_json, status,
		  foreground_timeout_ns, background_timeout_ns, result, is_error,
		  created_at, started_background_at, finished_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', 0, ?, ?, '', ?)`,
		id, in.ToolCallID, in.ToolName, in.Arguments, string(engine.JobRunning),
		int64(in.ForegroundTimeout), int64(in.BackgroundTimeout),
		nowStr, nowStr, nowStr,
	); err != nil {
		return engine.Job{}, fmt.Errorf("store: insert background job: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return engine.Job{}, fmt.Errorf("store: commit create job tx: %w", err)
	}
	return engine.Job{
		ID:                  id,
		ToolCallID:          in.ToolCallID,
		ToolName:            in.ToolName,
		Arguments:           in.Arguments,
		Status:              engine.JobRunning,
		ForegroundTimeout:   in.ForegroundTimeout,
		BackgroundTimeout:   in.BackgroundTimeout,
		CreatedAt:           now,
		StartedBackgroundAt: now,
		UpdatedAt:           now,
	}, nil
}

// GetJob 按 ID 查询单条后台任务；不存在时返回包裹 [engine.ErrNotFound] 的错误。
func (s *Store) GetJob(ctx context.Context, id string) (engine.Job, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, tool_call_id, tool_name, arguments_json, status,
		        foreground_timeout_ns, background_timeout_ns, result, is_error,
		        created_at, started_background_at, finished_at, updated_at
		 FROM background_jobs WHERE id = ?`, id,
	)
	return scanJobRow(row, id)
}

// ListJobs 按创建顺序返回后台任务；status 为空时返回全部状态。
func (s *Store) ListJobs(ctx context.Context, status engine.JobStatus) ([]engine.Job, error) {
	const cols = `SELECT id, tool_call_id, tool_name, arguments_json, status,
		foreground_timeout_ns, background_timeout_ns, result, is_error,
		created_at, started_background_at, finished_at, updated_at
		FROM background_jobs`
	var rows *sql.Rows
	var err error
	if status == "" {
		rows, err = s.db.QueryContext(ctx, cols+` ORDER BY seq ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, cols+` WHERE status = ? ORDER BY seq ASC`, string(status))
	}
	if err != nil {
		return nil, fmt.Errorf("store: list background jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []engine.Job
	for rows.Next() {
		job, err := scanJobRow(rows, "")
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate background jobs: %w", err)
	}
	return out, nil
}

// CompleteJob 在单事务内将运行中后台任务置为终态，并在指定 Todo 时原子写入统一待办队列。
//
// 若任务已处于终态，则幂等返回既有记录且 newlyNotified 为 false。
func (s *Store) CompleteJob(ctx context.Context, in engine.JobCompleteInput) (engine.Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return engine.Job{}, false, fmt.Errorf("store: begin complete job tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	job, err := scanJobRow(tx.QueryRowContext(ctx,
		`SELECT id, tool_call_id, tool_name, arguments_json, status,
		        foreground_timeout_ns, background_timeout_ns, result, is_error,
		        created_at, started_background_at, finished_at, updated_at
		 FROM background_jobs WHERE id = ?`, in.ID,
	), in.ID)
	if err != nil {
		return engine.Job{}, false, err
	}
	if job.Status != engine.JobRunning {
		return job, false, nil
	}

	now := in.FinishedAt
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowStr := now.Format(time.RFC3339Nano)
	isErrInt := 0
	if in.IsError {
		isErrInt = 1
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE background_jobs
		 SET status = ?, result = ?, is_error = ?, finished_at = ?, updated_at = ?
		 WHERE id = ?`,
		string(in.Status), in.Result, isErrInt, nowStr, nowStr, job.ID,
	); err != nil {
		return engine.Job{}, false, fmt.Errorf("store: update job %q: %w", job.ID, err)
	}
	job.Status = in.Status
	job.Result = in.Result
	job.IsError = in.IsError
	job.FinishedAt = now
	job.UpdatedAt = now

	newly := false
	if in.Todo != nil {
		newly, err = insertJobTodoTx(ctx, tx, jobTodoInsert{jobID: job.ID, notice: *in.Todo, now: now})
		if err != nil {
			return engine.Job{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return engine.Job{}, false, fmt.Errorf("store: commit complete job tx: %w", err)
	}
	return job, newly, nil
}

// InterruptRunningJobs 在单事务内把所有残留 running 任务标记为 [engine.JobInterrupted] 并写入待办队列。
//
// 再次调用时因任务状态已非 running 且待办表存在 (source, event_id) 唯一约束，不会重复产生中断事件。
func (s *Store) InterruptRunningJobs(ctx context.Context, now time.Time) ([]engine.Job, int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowStr := now.Format(time.RFC3339Nano)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("store: begin interrupt jobs tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT id, tool_call_id, tool_name, arguments_json, status,
		        foreground_timeout_ns, background_timeout_ns, result, is_error,
		        created_at, started_background_at, finished_at, updated_at
		 FROM background_jobs WHERE status = ? ORDER BY seq ASC`, string(engine.JobRunning),
	)
	if err != nil {
		return nil, 0, fmt.Errorf("store: query running jobs: %w", err)
	}
	var running []engine.Job
	for rows.Next() {
		job, err := scanJobRow(rows, "")
		if err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		running = append(running, job)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, fmt.Errorf("store: iterate running jobs: %w", err)
	}
	_ = rows.Close()

	if len(running) == 0 {
		return nil, 0, nil
	}
	newlyCount := 0
	for i := range running {
		job := &running[i]
		job.Status = engine.JobInterrupted
		job.Result = fmt.Sprintf("后台任务 %s（%s）因进程重启已中断，副作用不确定。", job.ID, job.ToolName)
		job.IsError = true
		job.FinishedAt = now
		job.UpdatedAt = now
		if _, err := tx.ExecContext(ctx,
			`UPDATE background_jobs
			 SET status = ?, result = ?, is_error = 1, finished_at = ?, updated_at = ?
			 WHERE id = ?`,
			string(job.Status), job.Result, nowStr, nowStr, job.ID,
		); err != nil {
			return nil, 0, fmt.Errorf("store: interrupt job %q: %w", job.ID, err)
		}
		raw, _ := json.Marshal(map[string]any{
			"job_id":    job.ID,
			"tool_name": job.ToolName,
			"status":    job.Status,
			"is_error":  job.IsError,
			"result":    job.Result,
		})
		newly, err := insertJobTodoTx(ctx, tx, jobTodoInsert{
			jobID: job.ID,
			notice: engine.JobTodoNotice{
				EventName: "job." + string(job.Status),
				Title:     fmt.Sprintf("background job %s %s (%s)", job.ID, job.Status, job.ToolName),
				Detail:    raw,
			},
			now: now,
		})
		if err != nil {
			return nil, 0, err
		}
		if newly {
			newlyCount++
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("store: commit interrupt jobs tx: %w", err)
	}
	return running, newlyCount, nil
}

// jobTodoInsert 汇总事务内写入后台任务待办通知所需的参数。
type jobTodoInsert struct {
	// jobID 是后台任务 ID，作为 (source, event_id) 幂等键。
	jobID string
	// notice 是待写入的待办通知内容。
	notice engine.JobTodoNotice
	// now 是记录时间。
	now time.Time
}

// insertJobTodoTx 在事务内以 (job, jobID) 幂等键把后台任务通知写入统一 todos 表。
func insertJobTodoTx(ctx context.Context, tx *sql.Tx, in jobTodoInsert) (bool, error) {
	id, err := nextTodoIDTx(ctx, tx)
	if err != nil {
		return false, err
	}
	nowStr := in.now.UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO todos
		 (id, title, detail, source, event_name, event_id, status, resolution, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
		id, in.notice.Title, string(in.notice.Detail), jobSource, in.notice.EventName, in.jobID,
		string(engine.TodoPending), nowStr, nowStr,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert job todo %q: %w", in.jobID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: job todo rows affected: %w", err)
	}
	return affected > 0, nil
}

// scanJobRow 把查询行解码为 [engine.Job]。
func scanJobRow(sc todoScanner, id string) (engine.Job, error) {
	var job engine.Job
	var statusStr, createdStr, startedStr, finishedStr, updatedStr string
	var fgNS, bgNS int64
	var isErrInt int
	err := sc.Scan(
		&job.ID, &job.ToolCallID, &job.ToolName, &job.Arguments, &statusStr,
		&fgNS, &bgNS, &job.Result, &isErrInt,
		&createdStr, &startedStr, &finishedStr, &updatedStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.Job{}, fmt.Errorf("%w: job %q", engine.ErrNotFound, id)
	}
	if err != nil {
		return engine.Job{}, fmt.Errorf("store: scan background job: %w", err)
	}
	job.Status = engine.JobStatus(statusStr)
	job.ForegroundTimeout = time.Duration(fgNS)
	job.BackgroundTimeout = time.Duration(bgNS)
	job.IsError = isErrInt != 0
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		job.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, startedStr); err == nil {
		job.StartedBackgroundAt = t
	}
	if finishedStr != "" {
		if t, err := time.Parse(time.RFC3339Nano, finishedStr); err == nil {
			job.FinishedAt = t
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		job.UpdatedAt = t
	}
	return job, nil
}

// ListUnforwardedJobNotices 返回已结束（completed、failed、timed_out、interrupted）且尚未标记通知已转发的后台任务。
func (s *Store) ListUnforwardedJobNotices(ctx context.Context) ([]engine.Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, tool_call_id, tool_name, arguments_json, status,
		        foreground_timeout_ns, background_timeout_ns, result, is_error,
		        created_at, started_background_at, finished_at, updated_at
		 FROM background_jobs
		 WHERE notice_forwarded = 0 AND status IN (?, ?, ?, ?)
		 ORDER BY seq ASC`,
		string(engine.JobCompleted), string(engine.JobFailed), string(engine.JobTimedOut), string(engine.JobInterrupted),
	)
	if err != nil {
		return nil, fmt.Errorf("store: list unforwarded job notices: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []engine.Job
	for rows.Next() {
		job, err := scanJobRow(rows, "")
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate unforwarded job notices: %w", err)
	}
	return out, nil
}

// MarkJobNoticeForwarded 标记某后台任务的终态通知已成功转发到待办队列。
func (s *Store) MarkJobNoticeForwarded(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE background_jobs SET notice_forwarded = 1 WHERE id = ?`, id,
	); err != nil {
		return fmt.Errorf("store: mark job notice forwarded %q: %w", id, err)
	}
	return nil
}
