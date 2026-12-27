package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/SongZihuan/hbot/contract"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
)

const (
	WireModeChatCompletions = "chat_completions"
	WireModeResponses       = "responses"
)

// OpenAIAdapter wraps github.com/openai/openai-go/v4 as a contract.Model.
// It supports both Chat Completions (default, broadest gateway compatibility)
// and Responses API via WireMode.
type OpenAIAdapter struct {
	client    openai.Client
	model     string
	wireMode  string
	maxTokens int
}

// NewOpenAI constructs an OpenAI-compatible model adapter.
func NewOpenAI(cfg Config) (*OpenAIAdapter, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("%w: openai model is required", contract.ErrInvalidConfig)
	}
	wireMode := strings.ToLower(strings.TrimSpace(cfg.WireMode))
	if wireMode == "" {
		wireMode = WireModeChatCompletions
	}
	if wireMode != WireModeChatCompletions && wireMode != WireModeResponses {
		return nil, fmt.Errorf("%w: unsupported openai wire_mode %q", contract.ErrInvalidConfig, cfg.WireMode)
	}

	hc := cloneHTTPClient(cfg.HTTPClient, cfg.AuthInjector)
	opts := []option.RequestOption{
		option.WithHTTPClient(hc),
		// Placeholder key so the SDK doesn't fail missing env checks when auth is
		// injected by vault HTTPAuthInjector at the RoundTripper boundary.
		option.WithAPIKey("vault-injected"),
	}
	if baseURL := strings.TrimSpace(cfg.BaseURL); baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
		if isLoopbackHTTP(baseURL) {
			opts = append(opts, option.WithUnsafeAllowHTTP())
		}
	}
	return &OpenAIAdapter{
		client:    openai.NewClient(opts...),
		model:     cfg.Model,
		wireMode:  wireMode,
		maxTokens: cfg.MaxTokens,
	}, nil
}

// Generate dispatches to Chat Completions or Responses API based on WireMode.
func (a *OpenAIAdapter) Generate(ctx context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	if a.wireMode == WireModeResponses {
		return a.generateResponses(ctx, req)
	}
	return a.generateChatCompletions(ctx, req)
}

func (a *OpenAIAdapter) generateChatCompletions(ctx context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, openai.SystemMessage(req.System))
	}
	for _, m := range req.Messages {
		switch m.Role {
		case contract.RoleSystem:
			msgs = append(msgs, openai.SystemMessage(m.Content))
		case contract.RoleUser:
			msgs = append(msgs, openai.UserMessage(m.Content))
		case contract.RoleAssistant:
			if len(m.ToolCalls) > 0 {
				var aMsg openai.ChatCompletionAssistantMessageParam
				if m.Content != "" {
					aMsg.Content.OfString = param.NewOpt(m.Content)
				}
				for _, tc := range m.ToolCalls {
					aMsg.ToolCalls = append(aMsg.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
						OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
							ID: tc.ID,
							Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
								Name:      tc.Name,
								Arguments: rawJSONString(tc.Arguments),
							},
						},
					})
				}
				msgs = append(msgs, openai.ChatCompletionMessageParamUnion{OfAssistant: &aMsg})
			} else {
				msgs = append(msgs, openai.AssistantMessage(m.Content))
			}
		case contract.RoleTool:
			if m.ToolResult != nil {
				msgs = append(msgs, openai.ToolMessage(m.ToolResult.Content, m.ToolResult.ToolCallID))
			}
		}
	}

	params := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(a.model),
		Messages: msgs,
	}
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = a.maxTokens
	}
	if maxTok > 0 {
		params.MaxTokens = openai.Int(int64(maxTok))
	}
	if len(req.Tools) > 0 {
		params.Tools = make([]openai.ChatCompletionToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
				Name:        t.Name,
				Description: openai.String(t.Description),
				Parameters:  decodeSchemaMap(t.InputSchema),
			}))
		}
	}

	resp, err := a.client.Chat.Completions.New(ctx, params)
	if err != nil {
		return nil, formatOpenAIError("llm/openai chat completions", err)
	}
	out := &contract.ModelResponse{
		Usage: contract.Usage{
			InputTokens:  int(resp.Usage.PromptTokens),
			OutputTokens: int(resp.Usage.CompletionTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: contract.StopReasonEndTurn,
	}
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		out.Content = ch.Message.Content
		for _, tc := range ch.Message.ToolCalls {
			fn := tc.Function
			out.ToolCalls = append(out.ToolCalls, contract.ToolCall{
				ID:        tc.ID,
				Name:      fn.Name,
				Arguments: normalizeJSONRaw(fn.Arguments),
			})
		}
		switch ch.FinishReason {
		case "tool_calls":
			out.StopReason = contract.StopReasonToolUse
		case "length":
			out.StopReason = contract.StopReasonMaxTokens
		}
	}
	return out, nil
}

func (a *OpenAIAdapter) generateResponses(ctx context.Context, req contract.ModelRequest) (*contract.ModelResponse, error) {
	items := make(responses.ResponseInputParam, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case contract.RoleUser:
			items = append(items, responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleUser))
		case contract.RoleAssistant:
			if m.Content != "" {
				items = append(items, responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleAssistant))
			}
			for _, tc := range m.ToolCalls {
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(rawJSONString(tc.Arguments), tc.ID, tc.Name))
			}
		case contract.RoleTool:
			if m.ToolResult != nil {
				item := responses.ResponseInputItemParamOfFunctionCallOutput(m.ToolResult.Content)
				if item.OfFunctionCallOutput != nil {
					item.OfFunctionCallOutput.CallID = param.NewOpt(m.ToolResult.ToolCallID)
				}
				items = append(items, item)
			}
		}
	}

	params := responses.ResponseNewParams{
		Model: shared.ResponsesModel(a.model),
		Input: responses.ResponseNewParamsInputUnion{OfInputItemList: items},
	}
	if strings.TrimSpace(req.System) != "" {
		params.Instructions = openai.String(req.System)
	}
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = a.maxTokens
	}
	if maxTok > 0 {
		params.MaxOutputTokens = openai.Int(int64(maxTok))
	}
	if len(req.Tools) > 0 {
		params.Tools = make([]responses.ToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			params.Tools = append(params.Tools, responses.ToolParamOfFunctionWithDescription(
				t.Name, t.Description, decodeSchemaMap(t.InputSchema), false,
			))
		}
	}

	resp, err := a.client.Responses.New(ctx, params)
	if err != nil {
		return nil, formatOpenAIError("llm/openai responses", err)
	}
	out := &contract.ModelResponse{
		Content: resp.OutputText(),
		Usage: contract.Usage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: contract.StopReasonEndTurn,
	}
	for _, item := range resp.Output {
		if item.Type == "function_call" {
			args := item.Arguments.OfString
			if args == "" && item.Arguments.OfResponseToolSearchCallArguments != nil {
				if raw, err := json.Marshal(item.Arguments.OfResponseToolSearchCallArguments); err == nil {
					args = string(raw)
				}
			}
			out.ToolCalls = append(out.ToolCalls, contract.ToolCall{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: normalizeJSONRaw(args),
			})
		}
	}
	if len(out.ToolCalls) > 0 {
		out.StopReason = contract.StopReasonToolUse
	}
	return out, nil
}

func formatOpenAIError(op string, err error) error {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) {
		detail := strings.TrimSpace(apiErr.RawJSON())
		if detail == "" {
			detail = strings.TrimSpace(apiErr.Message)
		}
		if detail == "" {
			detail = strings.TrimSpace(string(apiErr.DumpResponse(true)))
		}
		if len(detail) > 1024 {
			detail = detail[:1024] + "..."
		}
		if detail != "" {
			return fmt.Errorf("%s: %w (body=%s)", op, err, detail)
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}

func decodeSchemaMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return sanitizeSchema(m)
}

// sanitizeSchema normalizes JSON Schema 2020-12 output (e.g. from google/jsonschema-go)
// into strict OpenAI / OpenAI-compatible function-calling schemas.
func sanitizeSchema(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	delete(m, "$schema")
	delete(m, "additionalProperties")

	if rawType, ok := m["type"].([]any); ok {
		chosen := ""
		for _, elem := range rawType {
			if s, ok := elem.(string); ok && s != "null" && s != "" {
				chosen = s
				break
			}
		}
		if chosen == "" {
			chosen = "string"
		}
		m["type"] = chosen
	}

	if props, ok := m["properties"].(map[string]any); ok {
		for k, v := range props {
			if pm, ok := v.(map[string]any); ok {
				props[k] = sanitizeSchema(pm)
			}
		}
		m["properties"] = props
	} else if t, _ := m["type"].(string); t == "object" {
		m["properties"] = map[string]any{}
	}

	if items, ok := m["items"].(map[string]any); ok {
		m["items"] = sanitizeSchema(items)
	}
	return m
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

func normalizeJSONRaw(s string) json.RawMessage {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

func isLoopbackHTTP(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}
