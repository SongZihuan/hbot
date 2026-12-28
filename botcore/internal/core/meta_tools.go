package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	toolInboxMarkRead  = "inbox__mark_read"
	toolInboxList      = "inbox__list"
	toolHooksList      = "hooks__list"
	toolHooksMount     = "hooks__mount"
	toolHooksUnmount   = "hooks__unmount"
	toolRoutinesList   = "routines__list"
	toolRoutinesDefine = "routines__define"
	toolRoutinesDelete = "routines__delete"
)

func isMetaTool(name string) bool {
	switch name {
	case toolInboxMarkRead, toolInboxList,
		toolHooksList, toolHooksMount, toolHooksUnmount,
		toolRoutinesList, toolRoutinesDefine, toolRoutinesDelete:
		return true
	default:
		return false
	}
}

func (e *Engine) metaToolSpecs() []ToolSpec {
	specs := []ToolSpec{
		{
			Name:        toolInboxMarkRead,
			Description: "Acknowledge one or more delivered inbox events as read by their numeric inbox_id. All delivered events must be marked read before sleeping.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"event_ids":{"type":"array","items":{"type":"integer"},"description":"Numeric inbox_id values to mark as read"}},"required":["event_ids"]}`),
		},
		{
			Name:        toolInboxList,
			Description: "List persisted inbox events (status: unread, read, dead, or empty for all).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","enum":["unread","read","dead"]},"limit":{"type":"integer"}}}`),
		},
		{
			Name:        toolHooksList,
			Description: "List mounted lifecycle hooks (slot: before_system, before_wake, before_sleep, or empty for all).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"slot":{"type":"string","enum":["before_system","before_wake","before_sleep"]}}}`),
		},
		{
			Name:        toolRoutinesList,
			Description: "List defined declarative routine macros.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}
	if !e.cfg.DisableSelfMount {
		specs = append(specs,
			ToolSpec{
				Name:        toolHooksMount,
				Description: "Mount a tool (external MCP tool or routine__*) onto a lifecycle hook slot (before_system, before_wake, before_sleep).",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"slot":{"type":"string","enum":["before_system","before_wake","before_sleep"]},"tool":{"type":"string"},"args_template":{"type":"object","properties":{}},"order":{"type":"integer"},"timeout_ms":{"type":"integer"},"max_bytes":{"type":"integer"}},"required":["id","slot","tool"]}`),
			},
			ToolSpec{
				Name:        toolHooksUnmount,
				Description: "Unmount a lifecycle hook by ID.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
			},
			ToolSpec{
				Name:        toolRoutinesDefine,
				Description: "Define or update a declarative multi-step routine macro exposed as routine__<name>.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"description":{"type":"string"},"input_schema":{"type":"object","properties":{}},"steps":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"tool":{"type":"string"},"args":{"type":"object","properties":{}},"on_error":{"type":"string","enum":["stop","continue"]}},"required":["tool"]}},"output_template":{"type":"string"}},"required":["name","steps"]}`),
			},
			ToolSpec{
				Name:        toolRoutinesDelete,
				Description: "Delete a declarative routine macro by name.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
			},
		)
	}
	return specs
}

func metaErr(name, msg string) ToolResult {
	return ToolResult{Name: name, Content: msg, IsError: true}
}

func metaJSON(name string, v any) ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return metaErr(name, err.Error())
	}
	return ToolResult{Name: name, Content: string(raw)}
}

func (e *Engine) callMetaTool(ctx context.Context, name string, args []byte, markTurnRead func([]int64)) (ToolResult, error) {
	switch name {
	case toolInboxMarkRead:
		return e.metaInboxMarkRead(ctx, args, markTurnRead)
	case toolInboxList:
		return e.metaInboxList(ctx, args)
	case toolHooksList:
		return e.metaHooksList(ctx, args)
	case toolHooksMount:
		return e.metaHooksMount(ctx, args)
	case toolHooksUnmount:
		return e.metaHooksUnmount(ctx, args)
	case toolRoutinesList:
		return e.metaRoutinesList(ctx)
	case toolRoutinesDefine:
		return e.metaRoutinesDefine(ctx, args)
	case toolRoutinesDelete:
		return e.metaRoutinesDelete(ctx, args)
	default:
		return ToolResult{}, fmt.Errorf("%w: %s", ErrToolNotFound, name)
	}
}

func (e *Engine) metaInboxMarkRead(ctx context.Context, args []byte, markTurnRead func([]int64)) (ToolResult, error) {
	var p struct {
		EventIDs []int64 `json:"event_ids"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return metaErr(toolInboxMarkRead, fmt.Sprintf("invalid args: %v", err)), nil
	}
	if len(p.EventIDs) == 0 {
		return metaErr(toolInboxMarkRead, "event_ids must not be empty"), nil
	}
	if err := e.markInboxRead(ctx, p.EventIDs); err != nil {
		return metaErr(toolInboxMarkRead, err.Error()), nil
	}
	if markTurnRead != nil {
		markTurnRead(p.EventIDs)
	}
	return metaJSON(toolInboxMarkRead, map[string]any{"marked_read": p.EventIDs}), nil
}

func (e *Engine) metaInboxList(ctx context.Context, args []byte) (ToolResult, error) {
	var p struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return metaErr(toolInboxList, fmt.Sprintf("invalid args: %v", err)), nil
		}
	}
	if p.Limit <= 0 {
		p.Limit = 20
	}
	items, err := e.listInbox(ctx, InboxStatus(p.Status), p.Limit)
	if err != nil {
		return metaErr(toolInboxList, err.Error()), nil
	}
	return metaJSON(toolInboxList, items), nil
}

func (e *Engine) metaHooksList(ctx context.Context, args []byte) (ToolResult, error) {
	var p struct {
		Slot string `json:"slot"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return metaErr(toolHooksList, fmt.Sprintf("invalid args: %v", err)), nil
		}
	}
	hooks, err := e.hooks.List(ctx, HookSlot(p.Slot))
	if err != nil {
		return metaErr(toolHooksList, err.Error()), nil
	}
	return metaJSON(toolHooksList, hooks), nil
}

func (e *Engine) metaHooksMount(ctx context.Context, args []byte) (ToolResult, error) {
	if e.cfg.DisableSelfMount {
		return ToolResult{}, fmt.Errorf("%w: self-mounting hooks is disabled", ErrUnsupported)
	}
	var h HookSpec
	if err := json.Unmarshal(args, &h); err != nil {
		return metaErr(toolHooksMount, fmt.Sprintf("invalid args: %v", err)), nil
	}
	if !h.Slot.Valid() {
		return metaErr(toolHooksMount, fmt.Sprintf("invalid hook slot %q (allowed: before_system, before_wake, before_sleep)", h.Slot)), nil
	}
	if strings.TrimSpace(h.ID) == "" || strings.TrimSpace(h.Tool) == "" {
		return metaErr(toolHooksMount, "id and tool are required"), nil
	}
	if !e.toolExists(ctx, h.Tool) {
		return metaErr(toolHooksMount, fmt.Sprintf("tool %q not found", h.Tool)), nil
	}
	if err := e.hooks.Put(ctx, h); err != nil {
		return metaErr(toolHooksMount, err.Error()), nil
	}
	return metaJSON(toolHooksMount, map[string]any{"mounted": h.ID, "slot": h.Slot, "tool": h.Tool}), nil
}

func (e *Engine) metaHooksUnmount(ctx context.Context, args []byte) (ToolResult, error) {
	if e.cfg.DisableSelfMount {
		return ToolResult{}, fmt.Errorf("%w: self-unmounting hooks is disabled", ErrUnsupported)
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return metaErr(toolHooksUnmount, fmt.Sprintf("invalid args: %v", err)), nil
	}
	if strings.TrimSpace(p.ID) == "" {
		return metaErr(toolHooksUnmount, "id is required"), nil
	}
	if err := e.hooks.Delete(ctx, p.ID); err != nil {
		return metaErr(toolHooksUnmount, err.Error()), nil
	}
	return metaJSON(toolHooksUnmount, map[string]any{"unmounted": p.ID}), nil
}

func (e *Engine) metaRoutinesList(ctx context.Context) (ToolResult, error) {
	routines, err := e.routines.List(ctx)
	if err != nil {
		return metaErr(toolRoutinesList, err.Error()), nil
	}
	return metaJSON(toolRoutinesList, routines), nil
}

func (e *Engine) metaRoutinesDefine(ctx context.Context, args []byte) (ToolResult, error) {
	if e.cfg.DisableSelfMount {
		return ToolResult{}, fmt.Errorf("%w: self-defining routines is disabled", ErrUnsupported)
	}
	var r RoutineSpec
	if err := json.Unmarshal(args, &r); err != nil {
		return metaErr(toolRoutinesDefine, fmt.Sprintf("invalid args: %v", err)), nil
	}
	if err := e.routines.Put(ctx, r); err != nil {
		return metaErr(toolRoutinesDefine, err.Error()), nil
	}
	return metaJSON(toolRoutinesDefine, map[string]any{"defined": r.Name, "tool": QualifyRoutineName(r.Name)}), nil
}

func (e *Engine) metaRoutinesDelete(ctx context.Context, args []byte) (ToolResult, error) {
	if e.cfg.DisableSelfMount {
		return ToolResult{}, fmt.Errorf("%w: self-deleting routines is disabled", ErrUnsupported)
	}
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return metaErr(toolRoutinesDelete, fmt.Sprintf("invalid args: %v", err)), nil
	}
	if err := e.routines.Delete(ctx, p.Name); err != nil {
		return metaErr(toolRoutinesDelete, err.Error()), nil
	}
	return metaJSON(toolRoutinesDelete, map[string]any{"deleted": p.Name}), nil
}
