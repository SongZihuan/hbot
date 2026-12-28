package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// routinePrefix 是 Routine 暴露给模型时的工具名前缀。
	routinePrefix = "routine__"
	// maxRoutineDepth 限制 Routine 互相调用的最大深度，防止自循环。
	maxRoutineDepth = 4
)

// routineDepthKey 是在 context 中传递 Routine 调用深度的私有键类型。
type routineDepthKey struct{}

// QualifyRoutineName 生成 Routine 对模型可见的确定性工具名。
func QualifyRoutineName(name string) string {
	return routinePrefix + sanitizeIdentifier(name)
}

// RoutineExecutor 把声明式 JSON 宏 Routine 存成标准工具并执行。
//
// [StateStore] 为必填端口。
type RoutineExecutor struct {
	state StateStore
}

// NewRoutineExecutor 构造 [RoutineExecutor]。
//
// store 为必填；传入 nil 会立即 panic。
func NewRoutineExecutor(store StateStore) *RoutineExecutor {
	if store == nil {
		panic("core: StateStore is required")
	}
	return &RoutineExecutor{state: store}
}

// Seed 仅在尚不存在时写入默认 Routine。
func (e *RoutineExecutor) Seed(ctx context.Context, defaults []RoutineSpec) error {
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

// Put 校验并保存 Routine 定义。
func (e *RoutineExecutor) Put(ctx context.Context, r RoutineSpec) error {
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("%w: routine name is required", ErrInvalidConfig)
	}
	if len(r.Steps) == 0 {
		return fmt.Errorf("%w: routine %q requires at least one step", ErrInvalidConfig, r.Name)
	}
	for i, s := range r.Steps {
		if strings.TrimSpace(s.Tool) == "" {
			return fmt.Errorf("%w: routine %q step %d tool is required", ErrInvalidConfig, r.Name, i)
		}
		if strings.TrimSpace(s.ID) == "" {
			r.Steps[i].ID = fmt.Sprintf("step%d", i+1)
		}
	}
	return e.state.PutRoutine(ctx, r)
}

// Delete 按名称删除 Routine 定义。
func (e *RoutineExecutor) Delete(ctx context.Context, name string) error {
	return e.state.DeleteRoutine(ctx, name)
}

// List 返回全部已存 Routine 定义。
func (e *RoutineExecutor) List(ctx context.Context) ([]RoutineSpec, error) {
	return e.state.ListRoutines(ctx)
}

// ToolSpecs 把已存 Routine 转为限定名 ToolSpec。
func (e *RoutineExecutor) ToolSpecs(ctx context.Context) []ToolSpec {
	routines, err := e.List(ctx)
	if err != nil {
		return nil
	}
	out := make([]ToolSpec, 0, len(routines))
	for _, r := range routines {
		schema := r.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		desc := r.Description
		if desc == "" {
			desc = fmt.Sprintf("Declarative routine executing %d step(s)", len(r.Steps))
		}
		out = append(out, ToolSpec{
			Name:        QualifyRoutineName(r.Name),
			Description: desc,
			InputSchema: schema,
		})
	}
	return out
}

// Execute 以确定性方式运行指定 Routine，并带递归保护。
//
// 参数：
//   - qualifiedName：限定名或裸名均可。
//   - call：执行步骤绑定的底层工具。
//
// 深度超过 [maxRoutineDepth] 或入参 JSON 非法时，返回 IsError 结果而不是 error。
func (e *RoutineExecutor) Execute(ctx context.Context, qualifiedName string, rawArgs []byte, call ToolCaller) (ToolResult, error) {
	depth, _ := ctx.Value(routineDepthKey{}).(int)
	if depth >= maxRoutineDepth {
		return ToolResult{
			Name:    qualifiedName,
			Content: fmt.Sprintf("routine recursion depth limit (%d) exceeded", maxRoutineDepth),
			IsError: true,
		}, nil
	}

	routines, err := e.List(ctx)
	if err != nil {
		return ToolResult{}, err
	}
	var spec *RoutineSpec
	for i := range routines {
		if QualifyRoutineName(routines[i].Name) == qualifiedName || routines[i].Name == qualifiedName {
			spec = &routines[i]
			break
		}
	}
	if spec == nil {
		return ToolResult{}, fmt.Errorf("%w: routine %s", ErrToolNotFound, qualifiedName)
	}

	input := map[string]any{}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &input); err != nil {
			return ToolResult{
				Name:    qualifiedName,
				Content: fmt.Sprintf("invalid routine input JSON: %v", err),
				IsError: true,
			}, nil
		}
	}

	stepCtx := context.WithValue(ctx, routineDepthKey{}, depth+1)
	stepValues := make(map[string]any, len(spec.Steps))
	var stepTexts []string

	for _, s := range spec.Steps {
		out := runRoutineStep(stepCtx, routineStepInput{
			QualifiedName: qualifiedName,
			Step:          s,
			Input:         input,
			StepValues:    stepValues,
			Call:          call,
		})
		if out.Abort != nil {
			return *out.Abort, nil
		}
		stepValues[s.ID] = out.Value
		stepTexts = append(stepTexts, out.Text)
	}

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
	return ToolResult{
		Name:    qualifiedName,
		Content: content,
	}, nil
}

// routineStepInput 汇总执行 Routine 单步所需的上下文。
type routineStepInput struct {
	// QualifiedName 是当前 Routine 对模型可见的工具名，用于构造中止结果。
	QualifiedName string
	// Step 是当前要执行的步骤定义。
	Step RoutineStep
	// Input 是本次 Routine 调用的原始入参。
	Input map[string]any
	// StepValues 是此前各步的解析结果，供模板引用 {{steps.*}}。
	StepValues map[string]any
	// Call 执行该步骤绑定的底层工具。
	Call ToolCaller
}

// routineStepResult 是 Routine 单步执行结果。
type routineStepResult struct {
	// Text 是写入 Routine 汇总输出的步骤文本。
	Text string
	// Value 是供后续步骤模板引用的解析值。
	Value any
	// Abort 非空时表示本 Routine 应立即以该结果结束。
	Abort *ToolResult
}

// runRoutineStep 执行 Routine 的单步，并按 on_error 决定继续或中止。
func runRoutineStep(stepCtx context.Context, in routineStepInput) routineStepResult {
	s := in.Step
	if err := stepCtx.Err(); err != nil {
		return routineStepResult{Abort: &ToolResult{
			Name:    in.QualifiedName,
			Content: fmt.Sprintf("routine cancelled before step %s: %v", s.ID, err),
			IsError: true,
		}}
	}
	vars := map[string]any{
		"input": in.Input,
		"steps": in.StepValues,
	}
	args, err := RenderJSONTemplate(s.Args, vars)
	if err != nil {
		if s.OnError == "continue" {
			return routineStepResult{
				Text:  fmt.Sprintf("[%s]\nerror: %v", s.ID, err),
				Value: "error: " + err.Error(),
			}
		}
		return routineStepResult{Abort: &ToolResult{
			Name:    in.QualifiedName,
			Content: fmt.Sprintf("routine step %s args error: %v", s.ID, err),
			IsError: true,
		}}
	}
	res, err := in.Call(stepCtx, s.Tool, args)
	if err != nil || res.IsError {
		msg := res.Content
		if err != nil {
			msg = err.Error()
		}
		if s.OnError == "continue" {
			return routineStepResult{
				Text:  fmt.Sprintf("[%s]\nerror: %s", s.ID, msg),
				Value: "error: " + msg,
			}
		}
		return routineStepResult{Abort: &ToolResult{
			Name:    in.QualifiedName,
			Content: fmt.Sprintf("routine step %s (%s) failed: %s", s.ID, s.Tool, msg),
			IsError: true,
		}}
	}
	return routineStepResult{
		Text:  fmt.Sprintf("[%s]\n%s", s.ID, res.Content),
		Value: parseRoutineStepValue(res.Content),
	}
}

// parseRoutineStepValue 在步骤输出为 JSON 时解析为对象，便于后续模板引用。
func parseRoutineStepValue(content string) any {
	// 输出若是合法 JSON，模板可引用 {{steps.tasks.0.id}} 这类嵌套字段。
	var parsed any
	trimmed := strings.TrimSpace(content)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Unmarshal([]byte(trimmed), &parsed) == nil {
		return parsed
	}
	return content
}
