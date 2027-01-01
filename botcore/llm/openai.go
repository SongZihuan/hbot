package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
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

// OpenAIAdapter 把 github.com/openai/openai-go/v4 封装为 [llmcontract.Model]。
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
		return nil, fmt.Errorf("%w: openai model is required", llmcontract.ErrInvalidConfig)
	}
	wireMode := strings.ToLower(strings.TrimSpace(cfg.WireMode))
	if wireMode == "" {
		wireMode = WireModeChatCompletions
	}
	if wireMode != WireModeChatCompletions && wireMode != WireModeResponses {
		return nil, fmt.Errorf("%w: unsupported openai wire_mode %q", llmcontract.ErrUnsupported, cfg.WireMode)
	}

	hc := cloneHTTPClient(cfg.HTTPClient, cfg.AuthInjector)
	opts := []option.RequestOption{
		option.WithHTTPClient(hc),
		// 占位 Key：真实鉴权由 AuthInjector 在 RoundTripper 边界注入，避免 SDK 因缺少环境变量失败。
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
func (a *OpenAIAdapter) Generate(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	if a.wireMode == WireModeResponses {
		return a.generateResponses(ctx, req)
	}
	return a.generateChatCompletions(ctx, req)
}

// generateChatCompletions 把请求转成 Chat Completions 调用并映射回统一响应。
func (a *OpenAIAdapter) generateChatCompletions(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	clean := sanitizeMessages(req.Messages)
	msgs := make([]openai.ChatCompletionMessageParamUnion, 0, len(clean)+1)
	if strings.TrimSpace(req.System) != "" {
		msgs = append(msgs, openai.SystemMessage(req.System))
	}
	for _, m := range clean {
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
	out := &llmcontract.ThinkResponse{
		Usage: llmcontract.Usage{
			InputTokens:  int(resp.Usage.PromptTokens),
			OutputTokens: int(resp.Usage.CompletionTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: llmcontract.StopReasonEndTurn,
	}
	if len(resp.Choices) > 0 {
		applyChatChoice(out, resp.Choices[0])
	}
	return out, nil
}

// chatReasoning 从 Chat Completions 消息的扩展字段读取推理全文。
func chatReasoning(msg openai.ChatCompletionMessage) string {
	var extra struct {
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
	}
	if err := json.Unmarshal([]byte(msg.RawJSON()), &extra); err != nil {
		return ""
	}
	if extra.ReasoningContent != "" {
		return extra.ReasoningContent
	}
	return extra.Reasoning
}

// chatCompletionMessage 把一条对话消息转成 Chat Completions 消息。
func chatCompletionMessage(m llmcontract.Message) (openai.ChatCompletionMessageParamUnion, bool) {
	switch m.Role {
	case llmcontract.RoleSystem:
		return openai.SystemMessage(m.Content), true
	case llmcontract.RoleUser:
		return openai.UserMessage(m.Content), true
	case llmcontract.RoleAssistant:
		return chatAssistantMessage(m), true
	case llmcontract.RoleTool:
		if m.ToolResult == nil {
			return openai.ChatCompletionMessageParamUnion{}, false
		}
		return openai.ToolMessage(m.ToolResult.Content, m.ToolResult.ToolCallID), true
	default:
		return openai.ChatCompletionMessageParamUnion{}, false
	}
}

// chatAssistantMessage 构造带或不带 tool_calls 的助手消息。
func chatAssistantMessage(m llmcontract.Message) openai.ChatCompletionMessageParamUnion {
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
func applyChatChoice(out *llmcontract.ThinkResponse, ch openai.ChatCompletionChoice) {
	out.Content = ch.Message.Content
	out.Reasoning = chatReasoning(ch.Message)
	for _, tc := range ch.Message.ToolCalls {
		fn := tc.Function
		out.ToolCalls = append(out.ToolCalls, llmcontract.ToolCall{
			ID:        tc.ID,
			Name:      fn.Name,
			Arguments: normalizeJSONRaw(fn.Arguments),
		})
	}
	switch ch.FinishReason {
	case "tool_calls":
		out.StopReason = llmcontract.StopReasonToolUse
	case "length":
		out.StopReason = llmcontract.StopReasonMaxTokens
	}
}

// generateResponses 把请求转成 Responses API 调用并映射回统一响应。
func (a *OpenAIAdapter) generateResponses(ctx context.Context, req llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) {
	clean := sanitizeMessages(req.Messages)
	items := make(responses.ResponseInputParam, 0, len(clean))
	for _, m := range clean {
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
	out := &llmcontract.ThinkResponse{
		Content: resp.OutputText(),
		Usage: llmcontract.Usage{
			InputTokens:  int(resp.Usage.InputTokens),
			OutputTokens: int(resp.Usage.OutputTokens),
			TotalTokens:  int(resp.Usage.TotalTokens),
		},
		StopReason: llmcontract.StopReasonEndTurn,
	}
	out.ToolCalls = responsesToolCalls(resp.Output)
	out.Reasoning = responsesReasoning(resp.Output)
	if len(out.ToolCalls) > 0 {
		out.StopReason = llmcontract.StopReasonToolUse
	}
	return out, nil
}

// responsesReasoning 拼接 Responses 输出中的 reasoning 文本与摘要。
func responsesReasoning(output []responses.ResponseOutputItemUnion) string {
	var parts []string
	for _, item := range output {
		if item.Type != "reasoning" {
			continue
		}
		r := item.AsReasoning()
		for _, c := range r.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		for _, s := range r.Summary {
			if s.Text != "" {
				parts = append(parts, s.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// responsesInputItems 把一条对话消息转成 Responses 输入项。
func responsesInputItems(m llmcontract.Message) []responses.ResponseInputItemUnionParam {
	switch m.Role {
	case llmcontract.RoleUser:
		return []responses.ResponseInputItemUnionParam{
			responses.ResponseInputItemParamOfMessage(m.Content, responses.EasyInputMessageRoleUser),
		}
	case llmcontract.RoleAssistant:
		return responsesAssistantItems(m)
	case llmcontract.RoleTool:
		return responsesToolResultItems(m)
	default:
		return nil
	}
}

// responsesAssistantItems 把助手文本与 tool_calls 展开为 Responses 输入项。
func responsesAssistantItems(m llmcontract.Message) []responses.ResponseInputItemUnionParam {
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
func responsesToolResultItems(m llmcontract.Message) []responses.ResponseInputItemUnionParam {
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
func responsesToolCalls(output []responses.ResponseOutputItemUnion) []llmcontract.ToolCall {
	var calls []llmcontract.ToolCall
	for _, item := range output {
		if item.Type != "function_call" {
			continue
		}
		calls = append(calls, llmcontract.ToolCall{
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
