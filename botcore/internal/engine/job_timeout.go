package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

const (
	// jobParamForegroundTimeout 是模型覆盖前台超时的控制参数名。
	jobParamForegroundTimeout = "foreground_timeout"
	// jobParamBackgroundTimeout 是模型覆盖后台超时的控制参数名。
	jobParamBackgroundTimeout = "background_timeout"
)

// resolvedToolCall 保存解析并剥离超时控制参数后的调用与有效超时。
type resolvedToolCall struct {
	// call 是已剥离 foreground_timeout / background_timeout 的干净工具调用。
	call llmcontract.ToolCall
	// fg 是本次生效的前台超时时长（>=0）。
	fg time.Duration
	// bg 是本次生效的后台超时时长（>=0 或 -1）。
	bg time.Duration
}

// resolveToolCall 从工具调用参数中解析可选的超时覆盖值并校验上限。
//
// 若工具自身的 InputSchema 已定义 foreground_timeout 或 background_timeout，该字段视为工具自己的参数，
// 不作为引擎控制字段解析或剥离。校验通过后，会将控制字段从传给底层工具的 JSON 参数中剥离。
func resolveToolCall(call llmcontract.ToolCall, spec llmcontract.ToolSpec, policy llmcontract.ToolTimeoutPolicy) (resolvedToolCall, error) {
	out := resolvedToolCall{
		call: call,
		fg:   policy.DefaultForeground,
		bg:   policy.DefaultBackground,
	}
	trimmed := bytes.TrimSpace(call.Arguments)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		// 非对象或非法 JSON 交由底层工具按原样返回参数错误。
		return out, nil
	}

	var fg, bg time.Duration
	var fgChanged, bgChanged bool
	var err error
	if schemaDeclaresProperty(spec.InputSchema, jobParamForegroundTimeout) {
		fg = policy.DefaultForeground
	} else {
		fg, fgChanged, err = extractForegroundOverride(obj, policy)
		if err != nil {
			return resolvedToolCall{}, err
		}
	}
	if schemaDeclaresProperty(spec.InputSchema, jobParamBackgroundTimeout) {
		bg = policy.DefaultBackground
	} else {
		bg, bgChanged, err = extractBackgroundOverride(obj, policy)
	}
	if err != nil {
		return resolvedToolCall{}, err
	}
	out.fg = fg
	out.bg = bg
	if out.fg == 0 && out.bg == 0 {
		return resolvedToolCall{}, fmt.Errorf("%s and %s cannot both be 0", jobParamForegroundTimeout, jobParamBackgroundTimeout)
	}
	if fgChanged || bgChanged {
		clean, err := json.Marshal(obj)
		if err != nil {
			return resolvedToolCall{}, fmt.Errorf("marshal stripped arguments: %w", err)
		}
		out.call.Arguments = clean
	}
	return out, nil
}

// extractForegroundOverride 提取、剥离并校验可选的前台超时覆盖值。
func extractForegroundOverride(obj map[string]json.RawMessage, policy llmcontract.ToolTimeoutPolicy) (fg time.Duration, changed bool, err error) {
	raw, ok := obj[jobParamForegroundTimeout]
	if !ok {
		return policy.DefaultForeground, false, nil
	}
	delete(obj, jobParamForegroundTimeout)
	if isJSONNull(raw) {
		return policy.DefaultForeground, true, nil
	}
	d, err := parseTimeoutValue(raw)
	if err != nil {
		return 0, true, fmt.Errorf("invalid %s: %w", jobParamForegroundTimeout, err)
	}
	if d < 0 {
		return 0, true, fmt.Errorf("%s must be >= 0 (got %s)", jobParamForegroundTimeout, d)
	}
	if d > policy.MaxForeground {
		return 0, true, fmt.Errorf("%s %s exceeds max %s", jobParamForegroundTimeout, d, policy.MaxForeground)
	}
	return d, true, nil
}

// extractBackgroundOverride 提取、剥离并校验可选的后台超时覆盖值。
func extractBackgroundOverride(obj map[string]json.RawMessage, policy llmcontract.ToolTimeoutPolicy) (bg time.Duration, changed bool, err error) {
	raw, ok := obj[jobParamBackgroundTimeout]
	if !ok {
		return policy.DefaultBackground, false, nil
	}
	delete(obj, jobParamBackgroundTimeout)
	if isJSONNull(raw) {
		return policy.DefaultBackground, true, nil
	}
	d, err := parseTimeoutValue(raw)
	if err != nil {
		return 0, true, fmt.Errorf("invalid %s: %w", jobParamBackgroundTimeout, err)
	}
	if d < llmcontract.BackgroundTimeoutUnlimited {
		return 0, true, fmt.Errorf("%s must be >= 0 or -1 (got %s)", jobParamBackgroundTimeout, d)
	}
	if jobBgExceeds(d, policy.MaxBackground) {
		return 0, true, fmt.Errorf("%s %s exceeds max %s", jobParamBackgroundTimeout, jobFormatTimeoutValue(d), jobFormatTimeoutLimit(policy.MaxBackground))
	}
	return d, true, nil
}

// parseTimeoutValue 将 JSON 字符串（Go duration、"0"、"-1"）或数字秒数解析为 [time.Duration]。
func parseTimeoutValue(raw json.RawMessage) (time.Duration, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, fmt.Errorf("empty timeout value")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, err
		}
		s = strings.TrimSpace(s)
		switch s {
		case "0":
			return 0, nil
		case "-1":
			return llmcontract.BackgroundTimeoutUnlimited, nil
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, err
		}
		if d < 0 {
			return 0, fmt.Errorf("negative duration %q not allowed (use \"-1\" for unlimited background)", s)
		}
		return d, nil
	}
	var secs float64
	if err := json.Unmarshal(trimmed, &secs); err != nil {
		return 0, fmt.Errorf("must be a duration string or number of seconds")
	}
	if math.IsNaN(secs) || math.IsInf(secs, 0) {
		return 0, fmt.Errorf("timeout must be finite")
	}
	if secs == 0 {
		return 0, nil
	}
	if secs == -1 {
		return llmcontract.BackgroundTimeoutUnlimited, nil
	}
	if secs < 0 {
		return 0, fmt.Errorf("negative seconds %v not allowed (use -1 for unlimited background)", secs)
	}
	ns := secs * float64(time.Second)
	if ns > float64(math.MaxInt64) {
		return 0, fmt.Errorf("timeout seconds %v overflows duration", secs)
	}
	return time.Duration(ns), nil
}

// schemaDeclaresProperty 判断工具自身的 InputSchema 是否已定义名为 name 的入参。
func schemaDeclaresProperty(schema json.RawMessage, name string) bool {
	if len(schema) == 0 {
		return false
	}
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &parsed); err != nil {
		return false
	}
	_, ok := parsed.Properties[name]
	return ok
}

// isJSONNull 判断原始 JSON 片段是否为 null。
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// jobBgExceeds 判断后台超时 value 是否超过上限 maxVal（-1 视为无穷大）。
func jobBgExceeds(value, maxVal time.Duration) bool {
	if maxVal == llmcontract.BackgroundTimeoutUnlimited {
		return false
	}
	if value == llmcontract.BackgroundTimeoutUnlimited {
		return true
	}
	return value > maxVal
}

// jobFormatTimeoutValue 把后台超时时长格式化为可读文本。
func jobFormatTimeoutValue(d time.Duration) string {
	if d == llmcontract.BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	return d.String()
}

// jobFormatTimeoutLimit 把后台超时上限格式化为可读文本。
func jobFormatTimeoutLimit(d time.Duration) string {
	if d == llmcontract.BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	if d == 0 {
		return "0(disabled)"
	}
	return d.String()
}
