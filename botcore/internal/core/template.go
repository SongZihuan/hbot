package core

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var placeholderRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.\-]+)\s*\}\}`)

// RenderJSONTemplate walks a JSON template and substitutes {{path}} placeholders
// safely with JSON-encoded values so arbitrary characters never corrupt JSON.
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

// RenderTextTemplate replaces {{path}} placeholders in a plain text string.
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

// TruncateUTF8 truncates s to at most maxBytes without splitting multi-byte UTF-8 runes.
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
