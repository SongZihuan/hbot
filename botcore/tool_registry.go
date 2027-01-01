package botcore

import (
	"context"
	"fmt"
	"sort"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

// toolset 是供主循环同步调用的统一工具集合接口，使用 common/llm 类型。
//
// 幂等约定：不允许转后台（后台超时为 0）且具有副作用的工具，实现方必须自行保证幂等（例如使用去重 ID）；
// 前台超时或突发思考触发取消时，主循环只发送取消信号、不等待协程退出，并在工具结果中标注「副作用不确定」。
type toolset interface {
	ListTools() []llmcontract.ToolSpec
	Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error)
}

// validateRegisteredTools 校验全部已注册工具显式声明的超时策略。
func (r *runner) validateRegisteredTools() error {
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Timeout == nil {
				continue
			}
			if err := validateToolTimeoutPolicy(*spec.Timeout); err != nil {
				return fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
			}
		}
	}
	return nil
}

// effectiveToolPolicy 返回工具生效的超时策略并做兜底校验。
func (r *runner) effectiveToolPolicy(spec llmcontract.ToolSpec) (llmcontract.ToolTimeoutPolicy, error) {
	if spec.Timeout == nil {
		return r.defaultToolPolicy, nil
	}
	if err := validateToolTimeoutPolicy(*spec.Timeout); err != nil {
		return llmcontract.ToolTimeoutPolicy{}, fmt.Errorf("tool %q timeout policy: %w", spec.Name, err)
	}
	return *spec.Timeout, nil
}

// listTools 聚合全部已注册 [toolset] 的工具，按名称排序去重并注入超时覆盖参数说明。
func (r *runner) listTools() []llmcontract.ToolSpec {
	seen := make(map[string]struct{})
	var out []llmcontract.ToolSpec
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if _, ok := seen[spec.Name]; ok {
				continue
			}
			seen[spec.Name] = struct{}{}
			policy := r.defaultToolPolicy
			if spec.Timeout != nil {
				policy = *spec.Timeout
			}
			out = append(out, injectTimeoutSchema(spec, policy))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// resolveTool 按字典序定位声明了 toolName 的工具集及其定义。
func (r *runner) resolveTool(toolName string) (toolset, llmcontract.ToolSpec, bool) {
	for _, k := range r.sortedToolsetKeys() {
		ts := r.toolsets[k]
		if ts == nil {
			continue
		}
		for _, spec := range ts.ListTools() {
			if spec.Name == toolName {
				return ts, spec, true
			}
		}
	}
	return nil, llmcontract.ToolSpec{}, false
}

// sortedToolsetKeys 返回有序工具集名称，保证自动路由与工具列表顺序稳定。
func (r *runner) sortedToolsetKeys() []string {
	keys := make([]string, 0, len(r.toolsets))
	for k := range r.toolsets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
