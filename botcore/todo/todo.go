package todo

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	storecontract "github.com/SongZihuan/hbot/botcore/common/store"
)

// Service 封装 [storecontract.TodoStore]，管理外部事件入队、待办查询与单领域 todo__* 工具集。
type Service struct {
	// store 是统一待办队列持久化端口。
	store storecontract.TodoStore
	// logger 用于记录非致命日志。
	logger *slog.Logger
}

// New 构造 [Service]。
func New(store storecontract.TodoStore, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{store: store, logger: logger}
}

// EnqueueObservation 将外部观察幂等写入统一待办队列。
func (s *Service) EnqueueObservation(ctx context.Context, obs storecontract.ObservationRecord) (storecontract.TodoItem, bool, error) {
	if obs.Timestamp.IsZero() {
		obs.Timestamp = time.Now().UTC()
	}
	return s.store.EnqueueObservation(ctx, obs)
}

// ListPending 全量返回当前处于 [storecontract.TodoPending] 状态的待办，不设条数上限。
func (s *Service) ListPending(ctx context.Context) ([]storecontract.TodoItem, error) {
	return s.store.ListTodos(ctx, storecontract.TodoPending)
}

// PrepareDefer 校验待推迟的待办存在且处于 pending 状态，返回其完整记录供协调层安排定时唤醒。
func (s *Service) PrepareDefer(ctx context.Context, id string) (storecontract.TodoItem, error) {
	if strings.TrimSpace(id) == "" {
		return storecontract.TodoItem{}, fmt.Errorf("id is required")
	}
	item, err := s.store.GetTodo(ctx, id)
	if err != nil {
		return storecontract.TodoItem{}, err
	}
	if item.Status != storecontract.TodoPending {
		return storecontract.TodoItem{}, fmt.Errorf("todo %q is not pending (status=%s)", item.ID, item.Status)
	}
	return item, nil
}

// MarkDeferred 将已安排定时唤醒的待办标记为 deferred，返回更新后的记录。
func (s *Service) MarkDeferred(ctx context.Context, id, reason, schedOut string) (storecontract.TodoItem, error) {
	resolution := formatDeferResolution(reason, schedOut)
	return s.store.ResolveTodo(ctx, storecontract.TodoResolveInput{
		ID:         id,
		Status:     storecontract.TodoDeferred,
		Resolution: resolution,
	})
}

// formatDeferResolution 合并推迟原因与定时调度确认文本。
func formatDeferResolution(reason, schedOut string) string {
	r := strings.TrimSpace(reason)
	s := strings.TrimSpace(schedOut)
	switch {
	case r != "" && s != "":
		return r + " | " + s
	case r != "":
		return r
	default:
		return s
	}
}
