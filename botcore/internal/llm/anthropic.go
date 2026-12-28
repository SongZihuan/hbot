package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

const defaultAnthropicMaxTokens = 4096

// AnthropicAdapter 把 github.com/anthropics/anthropic-sdk-go/v2 封装为 core.Model。
type AnthropicAdapter struct {
	client    anthropic.Client
	model     string
	maxTokens int
}

// NewAnthropic 构造原生 Anthropic Messages API 适配器。
func NewAnthropic(cfg Config) (*AnthropicAdapter, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("%w: anthropic model is required", core.ErrInvalidConfig)
	}
	hc := cloneHTTPClient(cfg.HTTPClient, cfg.AuthInjector)
	opts := []option.RequestOption{
		option.WithHTTPClient(hc),
		// Placeholder API key; real auth header is injected by vault HTTPAuthInjector.
		option.WithAPIKey("vault-injected"),
	}
	if strings.TrimSpace(cfg.BaseURL) != "" {
		opts = append(opts, option.WithBaseURL(strings.TrimSpace(cfg.BaseURL)))
	}
	maxTok := cfg.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultAnthropicMaxTokens
	}
	return &AnthropicAdapter{
		client:    anthropic.NewClient(opts...),
		model:     cfg.Model,
		maxTokens: maxTok,
	}, nil
}

// Generate 调用原生 Anthropic Messages API。
func (a *AnthropicAdapter) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = a.maxTokens
	}

	msgs := anthropicMessages(req.Messages)

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(a.model),
		MaxTokens: int64(maxTok),
		Messages:  msgs,
	}
	if strings.TrimSpace(req.System) != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	params.Tools = anthropicTools(req.Tools)

	resp, err := a.client.Messages.New(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("llm/anthropic messages: %w", err)
	}

	out := &core.ModelResponse{
		Usage: core.Usage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			TotalTokens:  int(resp.Usage.InputTokens + resp.Usage.OutputTokens),
		},
		StopReason: core.StopReasonEndTurn,
	}
	out.Content, out.ToolCalls = parseAnthropicContent(resp.Content)
	out.StopReason = anthropicStopReason(string(resp.StopReason))
	return out, nil
}

func anthropicMessages(messages []core.Message) []anthropic.MessageParam {
	msgs := make([]anthropic.MessageParam, 0, len(messages))
	for _, m := range messages {
		if converted, ok := anthropicMessage(m); ok {
			msgs = append(msgs, converted)
		}
	}
	return msgs
}

func anthropicMessage(m core.Message) (anthropic.MessageParam, bool) {
	switch m.Role {
	case core.RoleUser:
		return anthropic.NewUserMessage(anthropic.NewTextBlock(m.Content)), true
	case core.RoleAssistant:
		blocks := anthropicAssistantBlocks(m)
		if len(blocks) == 0 {
			return anthropic.MessageParam{}, false
		}
		return anthropic.NewAssistantMessage(blocks...), true
	case core.RoleTool:
		if m.ToolResult == nil {
			return anthropic.MessageParam{}, false
		}
		return anthropic.NewUserMessage(
			anthropic.NewToolResultBlock(m.ToolResult.ToolCallID, m.ToolResult.Content, m.ToolResult.IsError),
		), true
	default:
		return anthropic.MessageParam{}, false
	}
}

func anthropicAssistantBlocks(m core.Message) []anthropic.ContentBlockParamUnion {
	blocks := make([]anthropic.ContentBlockParamUnion, 0, len(m.ToolCalls)+1)
	if m.Content != "" {
		blocks = append(blocks, anthropic.NewTextBlock(m.Content))
	}
	for _, tc := range m.ToolCalls {
		var input any = map[string]any{}
		if len(tc.Arguments) > 0 {
			_ = json.Unmarshal(tc.Arguments, &input)
		}
		blocks = append(blocks, anthropic.NewToolUseBlock(tc.ID, input, tc.Name))
	}
	return blocks
}

func anthropicTools(tools []core.ToolSpec) []anthropic.ToolUnionParam {
	if len(tools) == 0 {
		return nil
	}
	out := make([]anthropic.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		out = append(out, anthropicTool(t))
	}
	return out
}

func anthropicTool(t core.ToolSpec) anthropic.ToolUnionParam {
	schemaMap := decodeSchemaMap(t.InputSchema)
	schema := anthropic.ToolInputSchemaParam{
		Properties: schemaMap["properties"],
	}
	if reqList, ok := schemaMap["required"].([]any); ok {
		for _, r := range reqList {
			if s, ok := r.(string); ok {
				schema.Required = append(schema.Required, s)
			}
		}
	}
	tu := anthropic.ToolUnionParamOfTool(schema, t.Name)
	if tu.OfTool != nil && t.Description != "" {
		tu.OfTool.Description = anthropic.String(t.Description)
	}
	return tu
}

func parseAnthropicContent(blocks []anthropic.ContentBlockUnion) (string, []core.ToolCall) {
	var texts []string
	var calls []core.ToolCall
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text != "" {
				texts = append(texts, block.Text)
			}
		case "tool_use":
			calls = append(calls, core.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: normalizeJSONRaw(string(block.Input)),
			})
		}
	}
	return strings.Join(texts, "\n"), calls
}

func anthropicStopReason(reason string) core.StopReason {
	switch reason {
	case "tool_use":
		return core.StopReasonToolUse
	case "max_tokens":
		return core.StopReasonMaxTokens
	case "stop_sequence":
		return core.StopReasonStopSequence
	default:
		return core.StopReasonEndTurn
	}
}
