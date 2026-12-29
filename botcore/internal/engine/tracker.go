package engine

import (
	"context"
	"sort"
	"time"
)

// runningThink 记录单个正在执行的思考协程句柄。
type runningThink struct {
	// model 是该思考任务使用的已注册模型名。
	model string
	// cancel 用于取消该思考协程的上下文。
	cancel context.CancelFunc
}

// runningAction 记录单个正在执行的动作协程句柄与超时时间。
type runningAction struct {
	// toolName 是该动作调用的目标工具名，用于取消或超时时合成结果。
	toolName string
	// deadline 是该动作允许运行的最晚时刻，超过后由巡检触发 action_timeout。
	deadline time.Time
	// cancel 用于取消该动作协程的上下文。
	cancel context.CancelFunc
}

// taskTracker 对称跟踪全部活跃的 O（事件源）、T（思考）、A（动作）三类协程。
//
// 仅在 [runContext] 单协程事件循环内使用，无需互斥锁。
type taskTracker struct {
	// actionTimeout 是登记新动作协程时使用的默认超时时长。
	actionTimeout time.Duration
	// sources 按事件源 ID 记录全部活跃 O 协程的取消函数。
	sources map[string]context.CancelFunc
	// nextThinkID 单调递增，用于给每次思考分配唯一 ID。
	nextThinkID uint64
	// thinks 按 ThinkID 记录全部正在运行的思考协程，支持多模型并发与定向取消。
	thinks map[uint64]*runningThink
	// actions 按 CallID 记录全部尚未结算的活跃动作协程句柄。
	actions map[string]*runningAction
}

// newTaskTracker 构造 [taskTracker]。
func newTaskTracker(actionTimeout time.Duration) *taskTracker {
	return &taskTracker{
		actionTimeout: actionTimeout,
		sources:       make(map[string]context.CancelFunc),
		thinks:        make(map[uint64]*runningThink),
		actions:       make(map[string]*runningAction),
	}
}

// startSource 登记一个活跃事件源协程；若同名已存在，先取消旧实例。
func (t *taskTracker) startSource(id string, cancel context.CancelFunc) {
	if prev, ok := t.sources[id]; ok && prev != nil {
		prev()
	}
	t.sources[id] = cancel
}

// startThink 登记新的思考协程并返回唯一递增 ThinkID。
func (t *taskTracker) startThink(model string, cancel context.CancelFunc) uint64 {
	t.nextThinkID++
	id := t.nextThinkID
	t.thinks[id] = &runningThink{model: model, cancel: cancel}
	return id
}

// isThinking 报告当前是否至少有一个活跃思考协程。
func (t *taskTracker) isThinking() bool {
	return len(t.thinks) > 0
}

// activeThinks 返回当前全部活跃思考任务的有序视图。
func (t *taskTracker) activeThinks() []ThinkTaskView {
	if len(t.thinks) == 0 {
		return nil
	}
	out := make([]ThinkTaskView, 0, len(t.thinks))
	for id, th := range t.thinks {
		out = append(out, ThinkTaskView{ID: id, Model: th.model})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// finishThink 结束匹配的思考协程。
//
// 返回值：
//   - true：id 存在且已从跟踪表移除。
//   - false：id 已取消或不存在（属于过期结果）。
func (t *taskTracker) finishThink(id uint64) bool {
	if _, ok := t.thinks[id]; !ok {
		return false
	}
	delete(t.thinks, id)
	return true
}

// cancelThink 在 id 为 0 时取消全部活跃思考协程，否则仅取消指定 ThinkID。
func (t *taskTracker) cancelThink(id uint64) {
	if id == 0 {
		for tid, th := range t.thinks {
			if th.cancel != nil {
				th.cancel()
			}
			delete(t.thinks, tid)
		}
		return
	}
	if th, ok := t.thinks[id]; ok {
		delete(t.thinks, id)
		if th.cancel != nil {
			th.cancel()
		}
	}
}

// startAction 登记新的动作协程并设置超时截止时间。
func (t *taskTracker) startAction(callID, toolName string, cancel context.CancelFunc) {
	t.actions[callID] = &runningAction{
		toolName: toolName,
		deadline: time.Now().Add(t.actionTimeout),
		cancel:   cancel,
	}
}

// finishAction 移除已结束的动作协程。
//
// 返回值：
//   - true：callID 存在且已从跟踪表移除。
//   - false：callID 已提前结算或不存在。
func (t *taskTracker) finishAction(callID string) bool {
	if _, ok := t.actions[callID]; !ok {
		return false
	}
	delete(t.actions, callID)
	return true
}

// cancelAction 取消并移除指定动作协程。
//
// 返回值：
//   - toolName：被取消动作对应的工具名。
//   - ok == true：callID 存在并已触发取消函数；false 表示已不在跟踪表中。
func (t *taskTracker) cancelAction(callID string) (string, bool) {
	act, ok := t.actions[callID]
	if !ok {
		return "", false
	}
	delete(t.actions, callID)
	if act.cancel != nil {
		act.cancel()
	}
	return act.toolName, true
}

// activeActionCount 返回当前活跃动作协程数量。
func (t *taskTracker) activeActionCount() int {
	return len(t.actions)
}

// expiredActions 返回截至 now 已超时的全部活跃动作协程 CallID。
func (t *taskTracker) expiredActions(now time.Time) []string {
	var out []string
	for id, act := range t.actions {
		if !act.deadline.IsZero() && now.After(act.deadline) {
			out = append(out, id)
		}
	}
	return out
}

// cancelAll 在运行上下文退出时取消全部进行中的 O、T 与 A 协程。
func (t *taskTracker) cancelAll() {
	for id, cancel := range t.sources {
		if cancel != nil {
			cancel()
		}
		delete(t.sources, id)
	}
	t.cancelThink(0)
	for id, act := range t.actions {
		if act.cancel != nil {
			act.cancel()
		}
		delete(t.actions, id)
	}
}
