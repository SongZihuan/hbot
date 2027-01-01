package tests_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"

	"github.com/SongZihuan/hbot/botcore"
)

// chatMessage 描述假 LLM 服务收到的单条 OpenAI Chat Completions 消息。
type chatMessage struct {
	// Role 是消息角色。
	Role string `json:"role"`
	// Content 是消息正文。
	Content string `json:"content"`
	// ToolCallID 是 role=tool 时对应的工具调用 ID。
	ToolCallID string `json:"tool_call_id"`
}

// chatTool 描述假 LLM 服务收到的工具定义摘要。
type chatTool struct {
	// Function 保存工具函数名。
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

// chatCompletionRequest 描述假 LLM 服务收到的 Chat Completions 请求体。
type chatCompletionRequest struct {
	// Messages 是对话消息列表。
	Messages []chatMessage `json:"messages"`
	// Tools 是本次请求暴露的工具列表。
	Tools []chatTool `json:"tools"`
}

// newMockLLMServer 启动校验 /chat/completions 路径并解码请求体的 OpenAI 假服务。
func newMockLLMServer(t *testing.T, handle func(req chatCompletionRequest) map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		var req chatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := handle(req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newTestLLMConfig 返回指向假 httptest LLM 服务的 [botcore.LLMConfig]。
func newTestLLMConfig(srv *httptest.Server) botcore.LLMConfig {
	return botcore.LLMConfig{
		Provider:   "openai",
		Model:      "test-model",
		BaseURL:    srv.URL,
		WireMode:   "chat_completions",
		HTTPClient: srv.Client(),
	}
}

// toolCallParam 构造一条 OpenAI function tool_call JSON 对象。
func toolCallParam(id, name, arguments string) map[string]any {
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	}
}

// completeTodoCalls 为一组待办 ID 构造 todo__complete 工具调用列表。
func completeTodoCalls(idPrefix string, ids []string, notes string) []map[string]any {
	tcs := make([]map[string]any, 0, len(ids))
	for i, id := range ids {
		payload := map[string]string{"id": id}
		if notes != "" {
			payload["notes"] = notes
		}
		arg, _ := json.Marshal(payload)
		tcs = append(tcs, toolCallParam(idPrefix+"-"+strconv.Itoa(i), "todo__complete", string(arg)))
	}
	return tcs
}

// chatCompletionResp 构造 OpenAI Chat Completions 响应，按是否存在 toolCalls 自动设置 finish_reason。
func chatCompletionResp(id string, created int, content, reasoning string, toolCalls []map[string]any, usage map[string]any) map[string]any {
	msg := map[string]any{
		"role":    "assistant",
		"content": content,
	}
	if reasoning != "" {
		msg["reasoning_content"] = reasoning
	}
	finishReason := "stop"
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
		finishReason = "tool_calls"
	}
	if usage == nil {
		usage = map[string]any{"prompt_tokens": 2, "completion_tokens": 2, "total_tokens": 4}
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": finishReason,
			"message":       msg,
		}},
		"usage": usage,
	}
}

// todoIDRe 匹配提示词中待办条目的 ID。
var todoIDRe = regexp.MustCompile(`\[todo id=([^\s\]]+)`)

// extractTodoIDs 按出现顺序提取文本中的所有待办 ID。
func extractTodoIDs(text string) []string {
	matches := todoIDRe.FindAllStringSubmatch(text, -1)
	var out []string
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// lastUserContent 返回消息列表中最后一条 user 消息的正文；不存在时返回空串。
func lastUserContent(msgs []chatMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}
