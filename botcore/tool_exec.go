package botcore

import (
	"context"
	"encoding/json"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	"github.com/SongZihuan/hbot/botcore/job"
)

// foregroundOnlyToolset 为未显式声明超时策略的内置工具统一补齐仅允许前台执行的策略。
type foregroundOnlyToolset struct {
	// inner 是被包装的内置领域或协调工具集。
	inner toolset
	// fgTimeout 是仅允许前台执行的超时上限与默认值。
	fgTimeout time.Duration
}

// ListTools 复制工具定义并为未声明 Timeout 的条目补上仅前台超时策略。
func (w foregroundOnlyToolset) ListTools() []llmcontract.ToolSpec {
	src := w.inner.ListTools()
	if len(src) == 0 {
		return src
	}
	fg := foregroundOnlyPolicy(w.fgTimeout)
	out := make([]llmcontract.ToolSpec, len(src))
	for i, spec := range src {
		if spec.Timeout == nil {
			spec.Timeout = fg
		}
		out[i] = spec
	}
	return out
}

// Call 直接转发工具调用给底层工具集。
func (w foregroundOnlyToolset) Call(ctx context.Context, call llmcontract.ToolCall) (llmcontract.ToolResult, error) {
	return w.inner.Call(ctx, call)
}

// executeTool 按工具前后台超时策略与突发思考信号执行单个工具调用，并补齐配对字段 tool_call_id 与 name。
func (r *runner) executeTool(ctx context.Context, call llmcontract.ToolCall, urgentCh <-chan struct{}) job.ExecOutcome {
	ts, spec, ok := r.resolveTool(call.Name)
	if !ok {
		return job.ExecOutcome{
			Result: toolErrResult(call, "no toolset found for tool "+call.Name),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	policy, err := r.effectiveToolPolicy(spec)
	if err != nil {
		return job.ExecOutcome{
			Result: toolErrResult(call, err.Error()),
			Urgent: job.HasUrgentSignal(urgentCh),
		}
	}
	return r.jobs.Execute(ctx, job.ExecInput{
		Call:     call,
		Spec:     spec,
		Invoke:   ts.Call,
		Policy:   policy,
		UrgentCh: urgentCh,
	})
}

// toolJSONResult 将返回值序列化为成功工具结果。
func toolJSONResult(call llmcontract.ToolCall, v any) llmcontract.ToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolErrResult(call, err.Error())
	}
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(raw)}
}

// toolErrResult 构造业务错误工具结果。
func toolErrResult(call llmcontract.ToolCall, msg string) llmcontract.ToolResult {
	return llmcontract.ToolResult{ToolCallID: call.ID, Name: call.Name, Content: msg, IsError: true}
}
