package core

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// placeholderRe 匹配 {{path}} 模板占位符。
var placeholderRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.\-]+)\s*\}\}`)

// RenderJSONTemplate 遍历 JSON 模板，把 {{path}} 占位符安全替换为 JSON 编码值。
//
// 这样可避免任意字符破坏 JSON。空模板或 null 会回退为 {}。
func RenderJSONTemplate(raw json.RawMessage, vars map[string]any) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{}`), nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, fmt.Errorf("core: invalid args template JSON: %w", err)
	}
	rendered := renderAny(parsed, vars)
	out, err := json.Marshal(rendered)
	if err != nil {
		return nil, fmt.Errorf("core: marshal rendered args: %w", err)
	}
	return out, nil
}

// renderAny 递归渲染 JSON 模板节点中的占位符。
func renderAny(v any, vars map[string]any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = renderAny(val, vars)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = renderAny(val, vars)
		}
		return out
	case string:
		matches := placeholderRe.FindAllStringSubmatchIndex(x, -1)
		if len(matches) == 1 && matches[0][0] == 0 && matches[0][1] == len(x) {
			path := x[matches[0][2]:matches[0][3]]
			if resolved, ok := lookupPath(vars, path); ok {
				return resolved
			}
			return ""
		}
		if len(matches) == 0 {
			return x
		}
		return RenderTextTemplate(x, vars)
	default:
		return v
	}
}

// RenderTextTemplate 替换纯文本中的 {{path}} 占位符。
func RenderTextTemplate(tmpl string, vars map[string]any) string {
	return placeholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		val, ok := lookupPath(vars, sub[1])
		if !ok || val == nil {
			return ""
		}
		return formatTemplateValue(val)
	})
}

// formatTemplateValue 把模板变量格式化为可嵌入文本的字符串。
func formatTemplateValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.RawMessage:
		return string(x)
	case []byte:
		return string(x)
	case fmt.Stringer:
		return x.String()
	case map[string]any, []any:
		if raw, err := json.Marshal(x); err == nil {
			return string(raw)
		}
	}
	return fmt.Sprint(v)
}

// lookupPath 按点分路径读取模板变量，支持对象与数组下标。
func lookupPath(vars map[string]any, path string) (any, bool) {
	if len(vars) == 0 {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var cur any = vars
	for _, p := range parts {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[p]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(p)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

// TruncateUTF8 把 s 截断到最多 maxBytes，且不切断多字节 UTF-8 字符。
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	suffix := fmt.Sprintf("\n... [truncated: total %d bytes]", len(s))
	keep := maxBytes
	if keep > len(s) {
		keep = len(s)
	}
	for keep > 0 && !utf8.RuneStart(s[keep]) {
		keep--
	}
	return s[:keep] + suffix
}
