package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/botcore/internal/core"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
)

const (
	// WireModeChatCompletions 表示走 OpenAI Chat Completions 协议。
	WireModeChatCompletions = "chat_completions"
	// WireModeResponses 表示走 OpenAI Responses 协议。
	WireModeResponses = "responses"
)

// OpenAIAdapter 把 github.com/openai/openai-go/v4 封装为 [core.Model]。
//
// 默认走兼容面最广的 Chat Completions，也可通过 [Config.WireMode] 使用 Responses API。
type OpenAIAdapter struct {
	client    openai.Client
	model     string
	wireMode  string
	maxTokens int
}

// NewOpenAI 构造 OpenAI 兼容模型适配器。
//
// Model 必填；WireMode 为空时默认 [WireModeChatCompletions]。
func NewOpenAI(cfg Config) (*OpenAIAdapter, error) {
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, fmt.Errorf("%w: openai model is required", core.ErrInvalidConfig)
	}
	wireMode := strings.ToLower(strings.TrimSpace(cfg.WireMode))
	if wireMode == "" {
		wireMode = WireModeChatCompletions
	}
	if wireMode != WireModeChatCompletions && wireMode != WireModeResponses {
		return nil, fmt.Errorf("%w: unsupported openai wire_mode %q", core.ErrInvalidConfig, cfg.WireMode)
	}

	hc := cloneHTTPClient(cfg.HTTPClient, cfg.AuthInjector)
	opts := []option.RequestOption{
		option.WithHTTPClient(hc),
		// 占位 Key：真实鉴权由 HTTPAuthInjector 在 RoundTripper 边界注入，避免 SDK 因缺少环境变量失败。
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

// Generate 按 [OpenAIAdapter] 的 WireMode 分发到 Chat Completions 或 Responses API。
func (a *OpenAIAdapter) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if a.wireMode == WireModeResponses {
		return a.generateResponses(ctx, req)
	}
	return a.generateChatCompletions(ctx, req)
}

// generateChatCompletions 把内核请求转成 Chat Completions 调用并映射回统一响应。
func (a *OpenAIAdapter) generateChatCompletions(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, openai.SystemMessage(req.System))
	}
	for _, m := range req.Messages {
		if converted, ok := chatCompletionMessage(m); ok {
			msgs = append(msgs, converted)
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
	out := &core.ModelResponse{
		Usage: core.Usage{
			InputTokens:  int(resp.Usage.PromptTokens),
			OutputTokens: int(resp.Usage.CompletionTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: core.StopReasonEndTurn,
	}
	if len(resp.Choices) > 0 {
		applyChatChoice(out, resp.Choices[0])
	}
	return out, nil
}

// chatCompletionMessage 把一条时间线消息转成 Chat Completions 消息。
func chatCompletionMessage(m core.Message) (openai.ChatCompletionMessageParamUnion, bool) {
	switch m.Role {
	case core.RoleSystem:
		return openai.SystemMessage(m.Content), true
	case core.RoleUser:
		return openai.UserMessage(m.Content), true
	case core.RoleAssistant:
		return chatAssistantMessage(m), true
	case core.RoleTool:
		if m.ToolResult == nil {
			return openai.ChatCompletionMessageParamUnion{}, false
		}
		return openai.ToolMessage(m.ToolResult.Content, m.ToolResult.ToolCallID), true
	default:
		return openai.ChatCompletionMessageParamUnion{}, false
	}
}

// chatAssistantMessage 构造带或不带 tool_calls 的助手消息。
func chatAssistantMessage(m core.Message) openai.ChatCompletionMessageParamUnion {
	if len(m.ToolCalls) == 0 {
		return openai.AssistantMessage(m.Content)
	}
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
	return openai.ChatCompletionMessageParamUnion{OfAssistant: &aMsg}
}

// applyChatChoice 把 Chat Completions 的首个 choice 写回统一响应。
func applyChatChoice(out *core.ModelResponse, ch openai.ChatCompletionChoice) {
	out.Content = ch.Message.Content
	for _, tc := range ch.Message.ToolCalls {
		fn := tc.Function
		out.ToolCalls = append(out.ToolCalls, core.ToolCall{
			ID:        tc.ID,
			Name:      fn.Name,
			Arguments: normalizeJSONRaw(fn.Arguments),
		})
	}
	switch ch.FinishReason {
	case "tool_calls":
		out.StopReason = core.StopReasonToolUse
	case "length":
		out.StopReason = core.StopReasonMaxTokens
	}
}

// generateResponses 把内核请求转成 Responses API 调用并映射回统一响应。
func (a *OpenAIAdapter) generateResponses(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	items := make(responses.ResponseInputParam, 0, len(req.Messages))
	for _, m := range req.Messages {
		items = append(items, responsesInputItems(m)...)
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
	out := &core.ModelResponse{
		Content: resp.OutputText(),
		Usage: core.Usage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: core.StopReasonEndTurn,
	}
	out.ToolCalls = responsesToolCalls(resp.Output)
	if len(out.ToolCalls) > 0 {
		out.StopReason = core.StopReasonToolUse
	}
	return out, nil
}

// responsesInputItems 把一条时间线消息转成 Responses 输入项。
func responsesInputItems(m core.Message) []responses.ResponseInputItemUnionParam {
	switch m.Role {
	case core.RoleUser:
		return []responses.ResponseInputItemUnionParam{
			responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleUser),
		}
	case core.RoleAssistant:
		return responsesAssistantItems(m)
	case core.RoleTool:
		return responsesToolResultItems(m)
	default:
		return nil
	}
}

// responsesAssistantItems 把助手文本与 tool_calls 展开为 Responses 输入项。
func responsesAssistantItems(m core.Message) []responses.ResponseInputItemUnionParam {
	var items []responses.ResponseInputItemUnionParam
	if m.Content != "" {
		items = append(items, responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleAssistant))
	}
	for _, tc := range m.ToolCalls {
		items = append(items, responses.ResponseInputItemParamOfFunctionCall(rawJSONString(tc.Arguments), tc.ID, tc.Name))
	}
	return items
}

// responsesToolResultItems 把工具结果转成 Responses function_call_output。
func responsesToolResultItems(m core.Message) []responses.ResponseInputItemUnionParam {
	if m.ToolResult == nil {
		return nil
	}
	item := responses.ResponseInputItemParamOfFunctionCallOutput(m.ToolResult.Content)
	if item.OfFunctionCallOutput != nil {
		item.OfFunctionCallOutput.CallID = param.NewOpt(m.ToolResult.ToolCallID)
	}
	return []responses.ResponseInputItemUnionParam{item}
}

// responsesToolCalls 从 Responses 输出中提取函数调用。
func responsesToolCalls(output []responses.ResponseOutputItemUnion) []core.ToolCall {
	var calls []core.ToolCall
	for _, item := range output {
		if item.Type != "function_call" {
			continue
		}
		calls = append(calls, core.ToolCall{
			ID:        item.CallID,
			Name:      item.Name,
			Arguments: normalizeJSONRaw(responsesCallArgs(item)),
		})
	}
	return calls
}

// responsesCallArgs 读取 Responses 函数调用参数，兼容检索调用变体。
func responsesCallArgs(item responses.ResponseOutputItemUnion) string {
	args := item.Arguments.OfString
	if args == "" && item.Arguments.OfResponseToolSearchCallArguments != nil {
		if raw, err := json.Marshal(item.Arguments.OfResponseToolSearchCallArguments); err == nil {
			return string(raw)
		}
	}
	return args
}
