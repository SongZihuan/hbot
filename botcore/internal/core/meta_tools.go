package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/contract"
)

const (
	toolInboxMarkRead   = "inbox__mark_read"
	toolInboxList       = "inbox__list"
	toolHooksList       = "hooks__list"
	toolHooksMount      = "hooks__mount"
	toolHooksUnmount    = "hooks__unmount"
	toolRoutinesList    = "routines__list"
	toolRoutinesDefine  = "routines__define"
	toolRoutinesDelete  = "routines__delete"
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

func (e *Engine) metaToolSpecs() []contract.ToolSpec {
	specs := []contract.ToolSpec{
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
			contract.ToolSpec{
				Name:        toolHooksMount,
				Description: "Mount a tool (external MCP tool or routine__*) onto a lifecycle hook slot (before_system, before_wake, before_sleep).",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"slot":{"type":"string","enum":["before_system","before_wake","before_sleep"]},"tool":{"type":"string"},"args_template":{"type":"object","properties":{}},"order":{"type":"integer"},"timeout_ms":{"type":"integer"},"max_bytes":{"type":"integer"}},"required":["id","slot","tool"]}`),
			},
			contract.ToolSpec{
				Name:        toolHooksUnmount,
				Description: "Unmount a lifecycle hook by ID.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
			},
			contract.ToolSpec{
				Name:        toolRoutinesDefine,
				Description: "Define or update a declarative multi-step routine macro exposed as routine__<name>.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"description":{"type":"string"},"input_schema":{"type":"object","properties":{}},"steps":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"tool":{"type":"string"},"args":{"type":"object","properties":{}},"on_error":{"type":"string","enum":["stop","continue"]}},"required":["tool"]}},"output_template":{"type":"string"}},"required":["name","steps"]}`),
			},
			contract.ToolSpec{
				Name:        toolRoutinesDelete,
				Description: "Delete a declarative routine macro by name.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`),
			},
		)
	}
	return specs
}

func (e *Engine) callMetaTool(ctx context.Context, name string, args []byte, markTurnRead func([]int64)) (contract.ToolResult, error) {
	errRes := func(msg string) contract.ToolResult {
		return contract.ToolResult{Name: name, Content: msg, IsError: true}
	}
	jsonRes := func(v any) contract.ToolResult {
		raw, err := json.Marshal(v)
		if err != nil {
			return errRes(err.Error())
		}
		return contract.ToolResult{Name: name, Content: string(raw)}
	}

	switch name {
	case toolInboxMarkRead:
		var p struct {
			EventIDs []int64 `json:"event_ids"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return errRes(fmt.Sprintf("invalid args: %v", err)), nil
		}
		if len(p.EventIDs) == 0 {
			return errRes("event_ids must not be empty"), nil
		}
		if err := e.markInboxRead(ctx, p.EventIDs); err != nil {
			return errRes(err.Error()), nil
		}
		if markTurnRead != nil {
			markTurnRead(p.EventIDs)
		}
		return jsonRes(map[string]any{"marked_read": p.EventIDs}), nil

	case toolInboxList:
		var p struct {
			Status string `json:"status"`
			Limit  int    `json:"limit"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &p); err != nil {
				return errRes(fmt.Sprintf("invalid args: %v", err)), nil
			}
		}
		if p.Limit <= 0 {
			p.Limit = 20
		}
		items, err := e.listInbox(ctx, contract.InboxStatus(p.Status), p.Limit)
		if err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(items), nil

	case toolHooksList:
		var p struct {
			Slot string `json:"slot"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &p); err != nil {
				return errRes(fmt.Sprintf("invalid args: %v", err)), nil
			}
		}
		hooks, err := e.hooks.List(ctx, contract.HookSlot(p.Slot))
		if err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(hooks), nil

	case toolHooksMount:
		if e.cfg.DisableSelfMount {
			return contract.ToolResult{}, fmt.Errorf("%w: self-mounting hooks is disabled", contract.ErrUnsupported)
		}
		var h contract.HookSpec
		if err := json.Unmarshal(args, &h); err != nil {
			return errRes(fmt.Sprintf("invalid args: %v", err)), nil
		}
		if !h.Slot.Valid() {
			return errRes(fmt.Sprintf("invalid hook slot %q (allowed: before_system, before_wake, before_sleep)", h.Slot)), nil
		}
		if strings.TrimSpace(h.ID) == "" || strings.TrimSpace(h.Tool) == "" {
			return errRes("id and tool are required"), nil
		}
		if !e.toolExists(ctx, h.Tool) {
			return errRes(fmt.Sprintf("tool %q not found", h.Tool)), nil
		}
		if err := e.hooks.Put(ctx, h); err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(map[string]any{"mounted": h.ID, "slot": h.Slot, "tool": h.Tool}), nil

	case toolHooksUnmount:
		if e.cfg.DisableSelfMount {
			return contract.ToolResult{}, fmt.Errorf("%w: self-unmounting hooks is disabled", contract.ErrUnsupported)
		}
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return errRes(fmt.Sprintf("invalid args: %v", err)), nil
		}
		if strings.TrimSpace(p.ID) == "" {
			return errRes("id is required"), nil
		}
		if err := e.hooks.Delete(ctx, p.ID); err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(map[string]any{"unmounted": p.ID}), nil

	case toolRoutinesList:
		routines, err := e.routines.List(ctx)
		if err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(routines), nil

	case toolRoutinesDefine:
		if e.cfg.DisableSelfMount {
			return contract.ToolResult{}, fmt.Errorf("%w: self-defining routines is disabled", contract.ErrUnsupported)
		}
		var r contract.RoutineSpec
		if err := json.Unmarshal(args, &r); err != nil {
			return errRes(fmt.Sprintf("invalid args: %v", err)), nil
		}
		if err := e.routines.Put(ctx, r); err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(map[string]any{"defined": r.Name, "tool": QualifyRoutineName(r.Name)}), nil

	case toolRoutinesDelete:
		if e.cfg.DisableSelfMount {
			return contract.ToolResult{}, fmt.Errorf("%w: self-deleting routines is disabled", contract.ErrUnsupported)
		}
		var p struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return errRes(fmt.Sprintf("invalid args: %v", err)), nil
		}
		if err := e.routines.Delete(ctx, p.Name); err != nil {
			return errRes(err.Error()), nil
		}
		return jsonRes(map[string]any{"deleted": p.Name}), nil

	default:
		return contract.ToolResult{}, fmt.Errorf("%w: %s", ErrToolNotFound, name)
	}
}
