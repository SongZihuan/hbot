package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// EmbeddedMCPServer 是可选进程内模块（如 telegram/、notes/、workboard/、clock/）的消费端接口。
//
// 这些模块通过双向字节流（如 net.Pipe）暴露标准 MCP Server。
type EmbeddedMCPServer interface {
	Name() string
	ServeStream(ctx context.Context, rw io.ReadWriteCloser) error
}

// HTTPAuthInjector 是消费端接口，用于包装 http.RoundTripper。
//
// 宿主凭据只在传输边界注入，不会进入推理上下文。
type HTTPAuthInjector interface {
	RoundTripper(base http.RoundTripper) http.RoundTripper
}

// MCPHub 定义 [Engine] 消费的能力与事件端口。
type MCPHub interface {
	Start(ctx context.Context) error
	ListTools() []ToolSpec
	CallTool(ctx context.Context, qualifiedName string, args []byte) (ToolResult, error)
	Events() <-chan IncomingEvent
	Close() error
}

// EventTriage 在主工作循环之外，把入站事件分类为调度策略。
type EventTriage interface {
	Triage(ctx context.Context, in TriageInput) (TriageAction, error)
}

// DefaultTriage 实现零配置调度：忙碌时步间注入，否则下一轮唤醒。
type DefaultTriage struct{}

// Triage 实现 EventTriage。
func (DefaultTriage) Triage(_ context.Context, in TriageInput) (TriageAction, error) {
	if in.EngineBusy {
		return TriageInject, nil
	}
	return TriageNextTurn, nil
}

// ModelTriage 用快速轻量模型分类入站事件。
//
// 出错或响应非法时安全回退到 [DefaultTriage]。
type ModelTriage struct {
	model    Model
	fallback DefaultTriage
}

// NewModelTriage 构造基于模型的 [EventTriage] 分类器。
func NewModelTriage(m Model) *ModelTriage {
	return &ModelTriage{model: m}
}

// triageSystemPrompt 是分流小模型的系统提示，要求只返回 JSON 行动。
const triageSystemPrompt = `You are a fast event triage dispatcher for a single-mind digital employee.
Given an incoming event and whether the main brain is currently busy, respond ONLY with a JSON object:
{"action":"<action>"}
Allowed actions:
- "interrupt": urgent stop/cancel command or critical P0 alert requiring immediate interruption
- "inject": follow-up or relevant update to fold into the current busy turn at the next step
- "next_turn": normal event to handle right after the current turn (or wake now if idle)
- "passive": low-priority notification to accumulate without waking immediately
- "drop": clear spam/noise to discard`

// Triage 使用配置的轻量模型对 in 进行分类。
func (t *ModelTriage) Triage(ctx context.Context, in TriageInput) (TriageAction, error) {
	if t == nil || t.model == nil {
		return t.fallback.Triage(ctx, in)
	}
	payload := fmt.Sprintf("engine_busy: %v\ncurrent_activity: %s\nendpoint: %s\nevent_name: %s\ntext: %s",
		in.EngineBusy, in.CurrentActivity, in.Event.EndpointID, in.Event.EventName, TruncateUTF8(in.Event.Text, 1024))
	resp, err := t.model.Generate(ctx, ModelRequest{
		System:    triageSystemPrompt,
		Messages:  []Message{{Role: RoleUser, Content: payload}},
		MaxTokens: 64,
	})
	if err != nil {
		return t.fallback.Triage(ctx, in)
	}
	action := parseTriageAction(resp.Content)
	if !action.Valid() {
		return t.fallback.Triage(ctx, in)
	}
	return action, nil
}

// parseTriageAction 从模型输出中解析分流行动，兼容代码块包裹。
func parseTriageAction(raw string) TriageAction {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	var parsed struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(s), &parsed); err == nil {
		return TriageAction(strings.ToLower(strings.TrimSpace(parsed.Action)))
	}
	// 兜底接受裸 token。
	return TriageAction(strings.ToLower(strings.Trim(s, `"'`)))
}
