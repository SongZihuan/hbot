package engine

import (
	"context"
	"log/slog"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// signalWake 非阻塞向外部唤醒通道发送信号。
func (m *jobManager) signalWake() {
	if m.wakeCh == nil {
		return
	}
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// emitJob 通过事件槽记录一条后台任务状态变化事件。
func (m *jobManager) emitJob(job storecontract.Job) {
	if m.events == nil {
		return
	}
	m.events.Emit("job_status",
		slog.String("job_id", job.ID),
		slog.String("tool_call_id", job.ToolCallID),
		slog.String("tool_name", job.ToolName),
		slog.String("status", string(job.Status)),
	)
}

// recoverFailedFinish 处理终态落盘失败。
//
// 存储中任务已是终态时（例如任务状态已提交、只是通知转发失败），不再把句柄放回活跃表，
// 缺失的通知由下次启动时的补投修复。任务仍为 running 时把句柄放回活跃表，允许 job__cancel 管理；
// 若此时是后台超时落盘失败且工作协程已经结束，则改用协程的真实结果补写一次。
func (m *jobManager) recoverFailedFinish(in jobFinishInput) {
	stored, getErr := m.store.GetJob(context.Background(), in.handle.job.ID)
	terminal := getErr == nil && stored.Status != storecontract.JobRunning
	if terminal {
		m.emitJob(stored)
	}

	m.mu.Lock()
	if terminal || m.shuttingDown {
		m.mu.Unlock()
		return
	}
	var retry *jobFinishInput
	if in.status == storecontract.JobTimedOut && in.handle.workerResult != nil {
		r := *in.handle.workerResult
		retry = &r
	}
	// 重试前必须释放终态抢占标记，否则 finalizeBackground 会直接返回。
	in.handle.finalized = false
	if retry == nil {
		m.active[in.handle.job.ID] = in.handle
	}
	m.mu.Unlock()
	if retry != nil {
		m.finalizeBackground(*retry)
	}
}
