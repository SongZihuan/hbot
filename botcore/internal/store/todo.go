package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/engine"
)

// todoFileState 是 todo.json 的序列化根结构。
type todoFileState struct {
	// NextSeq 用于生成自增任务 ID（如 T1、T2）。
	NextSeq int64 `json:"next_seq"`
	// Items 按任务 ID 存放全部任务卡片。
	Items map[string]engine.TodoItem `json:"items"`
}

// CreateTodo 创建并持久化一条待办任务卡片；状态为空时默认 doing。
func (s *Store) CreateTodo(_ context.Context, in engine.TodoCreateInput) (engine.TodoItem, error) {
	if strings.TrimSpace(in.Title) == "" {
		return engine.TodoItem{}, errors.New("title is required")
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = "doing"
	}
	if !validTodoStatus(status) {
		return engine.TodoItem{}, fmt.Errorf("invalid status %q", status)
	}

	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	id := strings.TrimSpace(in.ID)
	if _, exists := s.todoState.Items[id]; id != "" && exists {
		return engine.TodoItem{}, fmt.Errorf("todo %q already exists", id)
	}
	s.todoState.NextSeq++
	if id == "" {
		for {
			id = fmt.Sprintf("T%d", s.todoState.NextSeq)
			if _, exists := s.todoState.Items[id]; !exists {
				break
			}
			s.todoState.NextSeq++
		}
	}
	now := time.Now().UTC()
	item := engine.TodoItem{
		ID:           id,
		Title:        strings.TrimSpace(in.Title),
		Status:       status,
		WaitingFor:   strings.TrimSpace(in.WaitingFor),
		NotifyTarget: strings.TrimSpace(in.NotifyTarget),
		Notes:        in.Notes,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.todoState.Items[id] = item
	if err := s.saveTodosLocked(); err != nil {
		return engine.TodoItem{}, err
	}
	return item, nil
}

// UpdateTodo 按补丁字段更新既有待办任务并原子落盘。
func (s *Store) UpdateTodo(_ context.Context, in engine.TodoUpdateInput) (engine.TodoItem, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	item, ok := s.todoState.Items[in.ID]
	if !ok {
		return engine.TodoItem{}, fmt.Errorf("todo %q not found", in.ID)
	}
	if err := applyTodoPatch(&item, in); err != nil {
		return engine.TodoItem{}, err
	}
	item.UpdatedAt = time.Now().UTC()
	s.todoState.Items[item.ID] = item
	if err := s.saveTodosLocked(); err != nil {
		return engine.TodoItem{}, err
	}
	return item, nil
}

// applyTodoPatch 把非 nil 的更新字段应用到 item，并校验状态取值。
func applyTodoPatch(item *engine.TodoItem, in engine.TodoUpdateInput) error {
	if in.Title != nil {
		item.Title = strings.TrimSpace(*in.Title)
	}
	if in.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*in.Status))
		if !validTodoStatus(st) {
			return fmt.Errorf("invalid status %q", st)
		}
		item.Status = st
	}
	if in.WaitingFor != nil {
		item.WaitingFor = strings.TrimSpace(*in.WaitingFor)
	}
	if in.NotifyTarget != nil {
		item.NotifyTarget = strings.TrimSpace(*in.NotifyTarget)
	}
	if in.Notes != nil {
		item.Notes = *in.Notes
	}
	return nil
}

// CompleteTodo 把目标任务标记为 done 并可选更新备注。
func (s *Store) CompleteTodo(_ context.Context, id, notes string) (engine.TodoItem, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	item, ok := s.todoState.Items[id]
	if !ok {
		return engine.TodoItem{}, fmt.Errorf("todo %q not found", id)
	}
	item.Status = "done"
	if notes != "" {
		item.Notes = notes
	}
	item.UpdatedAt = time.Now().UTC()
	s.todoState.Items[item.ID] = item
	if err := s.saveTodosLocked(); err != nil {
		return engine.TodoItem{}, err
	}
	return item, nil
}

// ListTodos 按状态过滤并返回待办任务（默认 active，排除 done）。
func (s *Store) ListTodos(_ context.Context, status string) ([]engine.TodoItem, error) {
	filter := strings.ToLower(strings.TrimSpace(status))
	if filter == "" {
		filter = "active"
	}
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	var out []engine.TodoItem
	for _, item := range s.todoState.Items {
		switch filter {
		case "all":
			out = append(out, item)
		case "active":
			if item.Status != "done" {
				out = append(out, item)
			}
		default:
			if item.Status == filter {
				out = append(out, item)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// loadTodos 从 todo.json 装载既有任务；文件不存在时尝试迁移旧版 workboard.json。
// 两个文件都不存在时保持空集合；迁移后保留旧文件作为备份。
func (s *Store) loadTodos() error {
	data, err := os.ReadFile(s.todoPath)
	legacy := false
	if errors.Is(err, os.ErrNotExist) {
		legacy = true
		data, err = os.ReadFile(filepath.Join(s.dataDir, "workboard.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("store: read todo: %w", err)
	}
	var st todoFileState
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("store: decode todo: %w", err)
	}
	if st.Items == nil {
		st.Items = make(map[string]engine.TodoItem)
	}
	s.todoState = st
	if legacy {
		if err := s.saveTodosLocked(); err != nil {
			return fmt.Errorf("store: migrate workboard: %w", err)
		}
	}
	return nil
}

// saveTodosLocked 在持有 [Store.todoMu] 的前提下把任务状态原子写入 todo.json。
func (s *Store) saveTodosLocked() error {
	raw, err := json.MarshalIndent(s.todoState, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.todoPath, append(raw, '\n'), 0o600)
}

// validTodoStatus 判断任务状态是否属于允许枚举。
func validTodoStatus(st string) bool {
	switch st {
	case "doing", "waiting", "blocked", "done":
		return true
	default:
		return false
	}
}
