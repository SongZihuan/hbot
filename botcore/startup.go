package botcore

import (
	"context"
	"fmt"
	"sync"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
)

// start 使用 startCtx 完成启动期恢复并按 runCtx 启动后台定时与事件源，返回收尾停止函数。
//
// 若启动恢复失败，会立即回滚已进入运行态的 [runner.jobs] 并返回错误；
// 调用方在主循环退出后调用返回的停止函数，会先停止事件源与定时调度，再关闭后台任务管理器。
func (r *runner) start(startCtx, runCtx context.Context) (func(), error) {
	r.jobs.ResetForRun(runCtx)
	if err := r.startupRecover(startCtx); err != nil {
		r.jobs.Shutdown()
		return nil, err
	}
	stopSources := r.startSources(runCtx)
	return func() {
		stopSources()
		r.jobs.Shutdown()
	}, nil
}

// startupRecover 在主循环启动前恢复中断后台任务并预加载持久化待办队列。
func (r *runner) startupRecover(ctx context.Context) error {
	interrupted, err := r.jobs.RecoverInterrupted(ctx)
	for _, j := range interrupted {
		r.emitJob(j)
	}
	r.jobs.EndRecovery()
	if err != nil {
		return err
	}
	if _, err := r.todo.ListPending(ctx); err != nil {
		return fmt.Errorf("botcore: load pending todos: %w", err)
	}
	return nil
}

// startSources 启动全部已注册后台事件源及定时调度协程，并返回取消并等待其退出的收尾函数。
func (r *runner) startSources(ctx context.Context) func() {
	srcCtx, cancelSources := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.cron.Run(srcCtx)
	}()
	for id, src := range r.sources {
		if src == nil {
			continue
		}
		wg.Add(1)
		go func(sourceID string, source mcpcontract.EventSource) {
			defer wg.Done()
			if err := source.Run(srcCtx, r.observationSink()); err != nil && srcCtx.Err() == nil {
				r.logger.Warn("botcore: event source exited with error", "source", sourceID, "err", err)
			}
		}(id, src)
	}
	return func() {
		cancelSources()
		wg.Wait()
	}
}
