package job

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

const (
	// ToolStatus 是查询后台任务状态的内置工具名。
	ToolStatus = "job__status"
	// ToolCancel 是取消运行中后台任务的内置工具名。
	ToolCancel = "job__cancel"
)

// jobReceipt 是工具转入后台时立即返回给模型的运行中回执。
type jobReceipt struct {
	// JobID 是新创建的后台任务 ID。
	JobID string `json:"job_id"`
	// Status 固定为 running。
	Status storecontract.JobStatus `json:"status"`
	// ToolName 是转入后台的工具名。
	ToolName string `json:"tool_name"`
	// BackgroundTimeout 是生效的后台超时描述（或 unlimited(-1)）。
	BackgroundTimeout string `json:"background_timeout"`
	// Message 提示模型完成后将作为新事件通知。
	Message string `json:"message"`
}

// ListTools 返回内置 job__* 工具集说明；超时策略由上层统一补齐为仅允许前台执行。
func (m *Manager) ListTools() []llmcontract.ToolSpec {
	return []llmcontract.ToolSpec{
		{
			Name:        ToolStatus,
			Description: "Query a background job by job_id or list background jobs filtered by status.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string","description":"Optional background job ID to inspect"},"status":{"type":"string","description":"Optional filter: running, completed, failed, timed_out, cancelled, interrupted, or all"}}}`),
		},
		{
			Name:        ToolCancel,
			Description: "Cancel a running background job. Does not wait for the underlying worker to exit; side effects are uncertain.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"job_id":{"type":"string","description":"Running background job ID to cancel"}},"required":["job_id"]}`),
		},
	}
}

// Call 执行内置 job__status 与 job__cancel 调用。
func (m *Manager) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	switch call.Name {
	case ToolStatus:
		return m.callStatus(ctx, call), nil
	case ToolCancel:
		return m.callCancel(ctx, call), nil
	default:
		return toolErrResult(call, "unknown job tool "+call.Name), nil
	}
}

// callStatus 处理 job__status 调用。
func (m *Manager) callStatus(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if len(call.Arguments) > 0 {
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
		}
	}
	if id := strings.TrimSpace(args.JobID); id != "" {
		job, err := m.store.GetJob(ctx, id)
		if err != nil {
			return toolErrResult(call, err.Error())
		}
		return toolJSONResult(call, job)
	}
	filter := strings.ToLower(strings.TrimSpace(args.Status))
	var status storecontract.JobStatus
	if filter != "" && filter != "all" {
		status = storecontract.JobStatus(filter)
	}
	jobs, err := m.store.ListJobs(ctx, status)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	if len(jobs) == 0 {
		return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: "[]"}
	}
	return toolJSONResult(call, jobs)
}

// callCancel 处理 job__cancel 调用，立即发送取消信号但不等待工作协程退出。
func (m *Manager) callCancel(ctx context.Context, call llmcontract.ToolCall) llmcontract.ToolResult {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return toolErrResult(call, fmt.Sprintf("invalid arguments JSON: %v", err))
	}
	id := strings.TrimSpace(args.JobID)
	if id == "" {
		return toolErrResult(call, "job_id is required")
	}

	m.mu.Lock()
	if m.isStoppingLocked() {
		m.mu.Unlock()
		return toolErrResult(call, "engine is shutting down")
	}
	// 仍在活跃表但已标记 finalized 的句柄，表示上一次取消已发出信号但终态落盘失败，允许重试落盘。
	handle, ok := m.active[id]
	if !ok {
		m.mu.Unlock()
		job, err := m.store.GetJob(ctx, id)
		if err != nil {
			return toolErrResult(call, err.Error())
		}
		return toolErrResult(call, fmt.Sprintf("job %s is not running (status=%s)", job.ID, job.Status))
	}
	handle.finalized = true
	if handle.timer != nil {
		handle.timer.Stop()
	}
	cancel := handle.cancel
	delete(m.active, id)
	m.dbWG.Add(1)
	m.mu.Unlock()
	defer m.dbWG.Done()

	if cancel != nil {
		cancel()
	}
	msg := fmt.Sprintf("后台任务 %s 已被取消，副作用不确定。", id)
	job, _, err := m.store.CompleteJob(context.Background(), storecontract.JobCompleteInput{
		ID:         id,
		Status:     storecontract.JobCancelled,
		Result:     msg,
		IsError:    true,
		FinishedAt: time.Now().UTC(),
	})
	if err != nil {
		// 取消信号已发出但终态未落盘，把句柄放回活跃表，便于再次调用 job__cancel 重试落盘。
		m.mu.Lock()
		m.active[id] = handle
		m.mu.Unlock()
		return toolErrResult(call, fmt.Sprintf("cancel job %s persist failed (signal sent, 副作用不确定): %v", id, err))
	}
	return toolJSONResult(call, job)
}

// normalizeToolResult 补齐 ToolCallID 与 Name，并将调用错误转成 IsError 工具结果。
func normalizeToolResult(call llmcontract.ToolCall, res llmcontract.ToolResult, err error) llmcontract.ToolResult {
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	res.ToolCallID = call.ID
	if res.Name == "" {
		res.Name = call.Name
	}
	return res
}

// runningReceipt 构造工具转入后台时立即返回给模型的回执。
func runningReceipt(call llmcontract.ToolCall, job storecontract.Job) llmcontract.ToolResult {
	return runningReceiptForReason(call, job, promoteTimeout)
}

// runningReceiptForReason 按转后台触发原因构造立即返回给模型的运行中回执。
func runningReceiptForReason(call llmcontract.ToolCall, job storecontract.Job, reason promoteReason) llmcontract.ToolResult {
	msg := "任务已转入后台运行；完成后结果会作为新事件进入待办队列并唤醒主循环。可用 job__status 查询或 job__cancel 取消。"
	if reason == promoteUrgent {
		msg = "因收到新事件触发突发思考，任务已立即转入后台运行；完成后结果会作为新事件进入待办队列并唤醒主循环。可用 job__status 查询或 job__cancel 取消。"
	}
	return toolJSONResult(call, jobReceipt{
		JobID:             job.ID,
		Status:            storecontract.JobRunning,
		ToolName:          job.ToolName,
		BackgroundTimeout: formatTimeoutValue(job.BackgroundTimeout),
		Message:           msg,
	})
}

// jobTodoNotice 构造后台任务终态写入统一待办队列的通知载荷。
func jobTodoNotice(job storecontract.Job) storecontract.JobTodoNotice {
	raw, _ := json.Marshal(map[string]any{
		"job_id":    job.ID,
		"tool_name": job.ToolName,
		"status":    job.Status,
		"is_error":  job.IsError,
		"result":    job.Result,
	})
	return storecontract.JobTodoNotice{
		EventName: "job." + string(job.Status),
		Title:     fmt.Sprintf("background job %s %s (%s)", job.ID, job.Status, job.ToolName),
		Detail:    raw,
	}
}

// formatInterruptedResult 生成重启中断任务的统一说明文本。
func formatInterruptedResult(job storecontract.Job) string {
	return fmt.Sprintf("后台任务 %s（%s）因进程重启已中断，副作用不确定。", job.ID, job.ToolName)
}

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造后台任务工具业务错误结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
