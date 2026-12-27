package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/contract"
	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

const defaultAnthropicMaxTokens = 4096

// AnthropicAdapter wraps github.com/anthropics/anthropic-sdk-go/v2 as a contract.Model.
type AnthropicAdapter struct {
	client    anthropic.Client
	model     string
	maxTokens int
}

// NewAnthropic constructs a native Anthropic Messages API adapter.
func NewAnthropic(cfg Config) (*AnthropicAdapter, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("%w: anthropic model is required", contract.ErrInvalidConfig)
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

// Generate calls the native Anthropic Messages API.
func (a *AnthropicAdapter) Generate(ctx context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = a.maxTokens
	}

	msgs := make([]anthropic.MessageParam, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case contract.RoleUser:
			msgs = append(msgs, anthropic.NewUserMessage(anthropic.NewTextBlock(m.Content)))
		case contract.RoleAssistant:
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
			if len(blocks) > 0 {
				msgs = append(msgs, anthropic.NewAssistantMessage(blocks...))
			}
		case contract.RoleTool:
			if m.ToolResult != nil {
				msgs = append(msgs, anthropic.NewUserMessage(
					anthropic.NewToolResultBlock(m.ToolResult.ToolCallID, m.ToolResult.Content, m.ToolResult.IsError),
				))
			}
		}
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(a.model),
		MaxTokens: int64(maxTok),
		Messages:  msgs,
	}
	if strings.TrimSpace(req.System) != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	if len(req.Tools) > 0 {
		params.Tools = make([]anthropic.ToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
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
			params.Tools = append(params.Tools, tu)
		}
	}

	resp, err := a.client.Messages.New(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("llm/anthropic messages: %w", err)
	}

	out := &contract.ModelResponse{
		Usage: contract.Usage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			TotalTokens:  int(resp.Usage.InputTokens + resp.Usage.OutputTokens),
		},
		StopReason: contract.StopReasonEndTurn,
	}
	var texts []string
	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				texts = append(texts, block.Text)
			}
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, contract.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: normalizeJSONRaw(string(block.Input)),
			})
		}
	}
	out.Content = strings.Join(texts, "\n")
	switch string(resp.StopReason) {
	case "tool_use":
		out.StopReason = contract.StopReasonToolUse
	case "max_tokens":
		out.StopReason = contract.StopReasonMaxTokens
	case "stop_sequence":
		out.StopReason = contract.StopReasonStopSequence
	}
	return out, nil
}
