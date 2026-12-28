package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/openai/openai-go/v4"
)

// formatOpenAIError 把 OpenAI SDK 错误附上截断后的响应体，便于排查网关问题。
func formatOpenAIError(op string, err error) error {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) {
		return fmt.Errorf("%s: %w", op, err)
	}
	detail := openaiErrorDetail(apiErr)
	if detail == "" {
		return fmt.Errorf("%s: %w", op, err)
	}
	return fmt.Errorf("%s: %w (body=%s)", op, err, detail)
}

// openaiErrorDetail 提取 OpenAI API 错误的可读细节并限制长度。
func openaiErrorDetail(apiErr *openai.Error) string {
	detail := strings.TrimSpace(apiErr.RawJSON())
	if detail == "" {
		detail = strings.TrimSpace(apiErr.Message)
	}
	if detail == "" {
		detail = strings.TrimSpace(string(apiErr.DumpResponse(true)))
	}
	if len(detail) > 1024 {
		return detail[:1024] + "..."
	}
	return detail
}

// decodeSchemaMap 把工具 InputSchema 解码为 map，失败时回退为空对象 Schema。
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

// sanitizeSchema 把 JSON Schema 2020-12 输出规范化为严格的 OpenAI 兼容函数调用 Schema。
//
// 例如 google/jsonschema-go 生成的 Schema 会去掉 $schema 等网关不接受的字段。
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

// rawJSONString 把工具参数转成字符串，空值回退为 {}。
func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

// normalizeJSONRaw 规范化模型返回的 JSON 参数字符串。
func normalizeJSONRaw(s string) json.RawMessage {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

// isLoopbackHTTP 判断 BaseURL 是否为本地 HTTP，以便允许非 TLS 回环地址。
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
