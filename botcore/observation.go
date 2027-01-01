package botcore

import (
	"context"

	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// observationSink 返回供后台事件源使用的写入回调。
//
// 仅在持久化入队成功后才补记 todo_in 并向容量为 1 的 wakeCh 非阻塞发信号，避免丢失新待办。
func (r *runner) observationSink() mcpcontract.ObservationSink {
	return func(ctx context.Context, obs mcpcontract.Observation) bool {
		if ctx.Err() != nil {
			return false
		}
		item, newly, err := r.todo.EnqueueObservation(ctx, mcpObservationToStore(obs))
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			r.logger.Error("botcore: enqueue observation failed", "endpoint", obs.EndpointID, "event_id", obs.EventID, "err", err)
			return true
		}
		if newly {
			r.notePendingTodos([]storecontract.TodoItem{item})
			r.signalWake()
		}
		return true
	}
}

// mcpObservationToStore 把 [mcpcontract.Observation] 逐字段转换为 [storecontract.ObservationRecord]。
func mcpObservationToStore(obs mcpcontract.Observation) storecontract.ObservationRecord {
	return storecontract.ObservationRecord{
		ID:         obs.ID,
		EndpointID: obs.EndpointID,
		EventID:    obs.EventID,
		EventName:  obs.EventName,
		Cursor:     obs.Cursor,
		Text:       obs.Text,
		RawData:    obs.RawData,
		Timestamp:  obs.Timestamp,
	}
}
