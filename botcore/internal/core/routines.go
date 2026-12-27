package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

const (
	routinePrefix   = "routine__"
	maxRoutineDepth = 4
)

type routineDepthKey struct{}

// QualifyRoutineName builds the deterministic model-visible tool name for a routine.
func QualifyRoutineName(name string) string {
	return routinePrefix + sanitizeIdentifier(name)
}

// RoutineExecutor stores and runs declarative JSON macro routines as standard tools.
type RoutineExecutor struct {
	memory contract.MemoryStore

	mu          sync.RWMutex
	memRoutines map[string]contract.RoutineSpec
}

// NewRoutineExecutor constructs a RoutineExecutor.
func NewRoutineExecutor(mem contract.MemoryStore) *RoutineExecutor {
	return &RoutineExecutor{
		memory:      mem,
		memRoutines: make(map[string]contract.RoutineSpec),
	}
}

// Seed inserts default routines only if not already present.
func (e *RoutineExecutor) Seed(ctx context.Context, defaults []contract.RoutineSpec) error {
	if len(defaults) == 0 {
		return nil
	}
	existing, err := e.List(ctx)
	if err != nil {
		return err
	}
	have := make(map[string]struct{}, len(existing))
	for _, r := range existing {
		have[r.Name] = struct{}{}
	}
	for _, r := range defaults {
		if _, ok := have[r.Name]; ok {
			continue
		}
		if err := e.Put(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// Put validates and stores a routine definition.
func (e *RoutineExecutor) Put(ctx context.Context, r contract.RoutineSpec) error {
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("%w: routine name is required", contract.ErrInvalidConfig)
	}
	if len(r.Steps) == 0 {
		return fmt.Errorf("%w: routine %q requires at least one step", contract.ErrInvalidConfig, r.Name)
	}
	for i, s := range r.Steps {
		if strings.TrimSpace(s.Tool) == "" {
			return fmt.Errorf("%w: routine %q step %d tool is required", contract.ErrInvalidConfig, r.Name, i)
		}
		if strings.TrimSpace(s.ID) == "" {
			r.Steps[i].ID = fmt.Sprintf("step%d", i+1)
		}
	}
	if e.memory != nil {
		return e.memory.PutRoutine(ctx, r)
	}
	r.UpdatedAt = time.Now().UTC()
	e.mu.Lock()
	e.memRoutines[r.Name] = r
	e.mu.Unlock()
	return nil
}

// Delete removes a routine definition by name.
func (e *RoutineExecutor) Delete(ctx context.Context, name string) error {
	if e.memory != nil {
		return e.memory.DeleteRoutine(ctx, name)
	}
	e.mu.Lock()
	delete(e.memRoutines, name)
	e.mu.Unlock()
	return nil
}

// List returns all stored routine definitions.
func (e *RoutineExecutor) List(ctx context.Context) ([]contract.RoutineSpec, error) {
	if e.memory != nil {
		return e.memory.ListRoutines(ctx)
	}
	e.mu.RLock()
	out := make([]contract.RoutineSpec, 0, len(e.memRoutines))
	for _, r := range e.memRoutines {
		out = append(out, r)
	}
	e.mu.RUnlock()
	return out, nil
}

// ToolSpecs converts stored routines into qualified contract.ToolSpec entries.
func (e *RoutineExecutor) ToolSpecs(ctx context.Context) []contract.ToolSpec {
	routines, err := e.List(ctx)
	if err != nil {
		return nil
	}
	out := make([]contract.ToolSpec, 0, len(routines))
	for _, r := range routines {
		schema := r.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		desc := r.Description
		if desc == "" {
			desc = fmt.Sprintf("Declarative routine executing %d step(s)", len(r.Steps))
		}
		out = append(out, contract.ToolSpec{
			Name:        QualifyRoutineName(r.Name),
			Description: desc,
			InputSchema: schema,
		})
	}
	return out
}

// Execute runs the named routine (qualified or bare name) deterministically with recursion protection.
func (e *RoutineExecutor) Execute(ctx context.Context, qualifiedName string, rawArgs []byte, call ToolCaller) (contract.ToolResult, error) {
	depth, _ := ctx.Value(routineDepthKey{}).(int)
	if depth >= maxRoutineDepth {
		return contract.ToolResult{
			Name:    qualifiedName,
			Content: fmt.Sprintf("routine recursion depth limit (%d) exceeded", maxRoutineDepth),
			IsError: true,
		}, nil
	}

	routines, err := e.List(ctx)
	if err != nil {
		return contract.ToolResult{}, err
	}
	var spec *contract.RoutineSpec
	for i := range routines {
		if QualifyRoutineName(routines[i].Name) == qualifiedName || routines[i].Name == qualifiedName {
			spec = &routines[i]
			break
		}
	}
	if spec == nil {
		return contract.ToolResult{}, fmt.Errorf("%w: routine %s", ErrToolNotFound, qualifiedName)
	}

	input := map[string]any{}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &input); err != nil {
			return contract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("invalid routine input JSON: %v", err),
				IsError: true,
			}, nil
		}
	}

	stepCtx := context.WithValue(ctx, routineDepthKey{}, depth+1)
	stepValues := make(map[string]any, len(spec.Steps))
	var stepOrder []string
	var stepTexts []string

	for _, s := range spec.Steps {
		if err := stepCtx.Err(); err != nil {
			return contract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("routine cancelled before step %s: %v", s.ID, err),
				IsError: true,
			}, nil
		}
		vars := map[string]any{
			"input": input,
			"steps": stepValues,
		}
		args, err := RenderJSONTemplate(s.Args, vars)
		if err != nil {
			if s.OnError == "continue" {
				stepValues[s.ID] = "error: " + err.Error()
				stepOrder = append(stepOrder, s.ID)
				stepTexts = append(stepTexts, fmt.Sprintf("[%s]\nerror: %v", s.ID, err))
				continue
			}
			return contract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("routine step %s args error: %v", s.ID, err),
				IsError: true,
			}, nil
		}
		res, err := call(stepCtx, s.Tool, args)
		if err != nil || res.IsError {
			msg := res.Content
			if err != nil {
				msg = err.Error()
			}
			if s.OnError == "continue" {
				stepValues[s.ID] = "error: " + msg
				stepOrder = append(stepOrder, s.ID)
				stepTexts = append(stepTexts, fmt.Sprintf("[%s]\nerror: %s", s.ID, msg))
				continue
			}
			return contract.ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("routine step %s (%s) failed: %s", s.ID, s.Tool, msg),
				IsError: true,
			}, nil
		}
		// Parse JSON output when valid so templates can reference nested fields like {{steps.tasks.0.id}}.
		var parsed any
		trimmed := strings.TrimSpace(res.Content)
		if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Unmarshal([]byte(trimmed), &parsed) == nil {
			stepValues[s.ID] = parsed
		} else {
			stepValues[s.ID] = res.Content
		}
		stepOrder = append(stepOrder, s.ID)
		stepTexts = append(stepTexts, fmt.Sprintf("[%s]\n%s", s.ID, res.Content))
	}

	_ = stepOrder
	finalVars := map[string]any{
		"input": input,
		"steps": stepValues,
	}
	var content string
	if strings.TrimSpace(spec.OutputTemplate) != "" {
		content = RenderTextTemplate(spec.OutputTemplate, finalVars)
	} else {
		content = strings.Join(stepTexts, "\n\n")
	}
	return contract.ToolResult{
		Name:    qualifiedName,
		Content: content,
	}, nil
}
