package core

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

const (
	defaultHookTimeoutMs     = 5000
	defaultHookMaxBytes      = 4096
	defaultHookTotalMaxBytes = 16384
)

// ToolCaller executes a qualified tool (external MCP, routine, or meta-tool).
type ToolCaller func(ctx context.Context, qualifiedName string, args []byte) (contract.ToolResult, error)

// HookRunner stores and executes lifecycle hooks attached to before_system, before_wake,
// and before_sleep slots. It persists via contract.MemoryStore when available, falling
// back to an in-memory map for stateless runs/tests.
type HookRunner struct {
	memory contract.MemoryStore
	logger *slog.Logger

	mu       sync.RWMutex
	memHooks map[string]contract.HookSpec
}

// NewHookRunner constructs a HookRunner.
func NewHookRunner(mem contract.MemoryStore, logger *slog.Logger) *HookRunner {
	if logger == nil {
		logger = slog.Default()
	}
	return &HookRunner{
		memory:   mem,
		logger:   logger,
		memHooks: make(map[string]contract.HookSpec),
	}
}

// Seed inserts default hooks only if their ID is not already present.
func (r *HookRunner) Seed(ctx context.Context, defaults []contract.HookSpec) error {
	if len(defaults) == 0 {
		return nil
	}
	existing, err := r.List(ctx, "")
	if err != nil {
		return err
	}
	have := make(map[string]struct{}, len(existing))
	for _, h := range existing {
		have[h.ID] = struct{}{}
	}
	for _, h := range defaults {
		if _, ok := have[h.ID]; ok {
			continue
		}
		if err := r.Put(ctx, h); err != nil {
			return err
		}
	}
	return nil
}

// Put stores or updates a hook specification.
func (r *HookRunner) Put(ctx context.Context, h contract.HookSpec) error {
	if r.memory != nil {
		return r.memory.PutHook(ctx, h)
	}
	h.UpdatedAt = time.Now().UTC()
	r.mu.Lock()
	r.memHooks[h.ID] = h
	r.mu.Unlock()
	return nil
}

// Delete removes a hook by ID.
func (r *HookRunner) Delete(ctx context.Context, id string) error {
	if r.memory != nil {
		return r.memory.DeleteHook(ctx, id)
	}
	r.mu.Lock()
	delete(r.memHooks, id)
	r.mu.Unlock()
	return nil
}

// List returns hooks for slot (or all slots when slot is empty), sorted by slot, order, id.
func (r *HookRunner) List(ctx context.Context, slot contract.HookSlot) ([]contract.HookSpec, error) {
	if r.memory != nil {
		return r.memory.ListHooks(ctx, slot)
	}
	r.mu.RLock()
	out := make([]contract.HookSpec, 0, len(r.memHooks))
	for _, h := range r.memHooks {
		if slot == "" || h.Slot == slot {
			out = append(out, h)
		}
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Slot != out[j].Slot {
			return out[i].Slot < out[j].Slot
		}
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// RunSlot executes all hooks mounted on slot and returns their combined output bounded by maxTotalBytes.
// Errors and timeouts never abort wakeup or falsely reject sleep.
func (r *HookRunner) RunSlot(ctx context.Context, slot contract.HookSlot, vars map[string]any, call ToolCaller, maxTotalBytes int) string {
	hooks, err := r.List(ctx, slot)
	if err != nil {
		r.logger.Warn("core: list hooks failed", "slot", slot, "err", err)
		return ""
	}
	if len(hooks) == 0 || call == nil {
		return ""
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = defaultHookTotalMaxBytes
	}

	var sections []string
	total := 0
	for _, h := range hooks {
		if ctx.Err() != nil {
			break
		}
		timeout := time.Duration(h.TimeoutMs) * time.Millisecond
		if timeout <= 0 {
			timeout = defaultHookTimeoutMs * time.Millisecond
		}
		maxBytes := h.MaxBytes
		if maxBytes <= 0 {
			maxBytes = defaultHookMaxBytes
		}

		args, err := RenderJSONTemplate(h.ArgsTemplate, vars)
		if err != nil {
			r.logger.Warn("core: render hook args failed", "hook", h.ID, "slot", slot, "err", err)
			if slot != contract.HookBeforeSleep {
				sections = append(sections, "[hook "+h.ID+" error: "+err.Error()+"]")
			}
			continue
		}

		hookCtx, cancel := context.WithTimeout(ctx, timeout)
		res, callErr := call(hookCtx, h.Tool, json.RawMessage(args))
		cancel()

		if callErr != nil {
			r.logger.Warn("core: hook execution failed", "hook", h.ID, "slot", slot, "tool", h.Tool, "err", callErr)
			if slot != contract.HookBeforeSleep {
				sections = append(sections, "[hook "+h.ID+" error: "+callErr.Error()+"]")
			}
			continue
		}
		if res.IsError {
			r.logger.Warn("core: hook tool returned error", "hook", h.ID, "slot", slot, "tool", h.Tool, "content", TruncateUTF8(res.Content, 256))
			if slot != contract.HookBeforeSleep {
				sections = append(sections, "[hook "+h.ID+" error: "+TruncateUTF8(strings.TrimSpace(res.Content), maxBytes)+"]")
			}
			continue
		}
		text := strings.TrimSpace(res.Content)
		if text == "" {
			continue
		}
		text = TruncateUTF8(text, maxBytes)
		if total+len(text) > maxTotalBytes {
			rem := maxTotalBytes - total
			if rem > 0 {
				sections = append(sections, TruncateUTF8(text, rem))
			}
			break
		}
		sections = append(sections, text)
		total += len(text)
	}
	return strings.Join(sections, "\n\n")
}
