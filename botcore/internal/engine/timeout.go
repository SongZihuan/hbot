package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	// BackgroundTimeoutUnlimited 表示后台任务不设超时上限，直至完成或被模型取消。
	BackgroundTimeoutUnlimited time.Duration = -1

	// defaultActionTimeout 是未配置 ActionTimeout 时的默认前台超时。
	defaultActionTimeout = 2 * time.Minute
	// defaultExternalBackgroundTimeout 是兼容外部/MCP 工具的默认后台超时。
	defaultExternalBackgroundTimeout = 10 * time.Minute
	// defaultExternalMaxBackgroundTimeout 是兼容外部/MCP 工具的默认后台超时上限。
	defaultExternalMaxBackgroundTimeout = 30 * time.Minute

	// paramForegroundTimeout 是模型覆盖前台超时的控制参数名。
	paramForegroundTimeout = "foreground_timeout"
	// paramBackgroundTimeout 是模型覆盖后台超时的控制参数名。
	paramBackgroundTimeout = "background_timeout"
)

// ToolTimeoutPolicy 声明单个工具的前后台超时默认值与上限。
//
// 约束规则：
//   - 前台超时（DefaultForeground / MaxForeground）必须 >= 0，禁止 -1 及其他负数；0 表示一开始就转后台。
//   - 后台超时（DefaultBackground / MaxBackground）必须 >= 0 或等于 [BackgroundTimeoutUnlimited]（-1）；
//     0 表示不允许转后台，-1 表示不限时直至完成或取消。
//   - DefaultForeground 与 DefaultBackground 不能同时为 0。
//   - 默认值不能超过对应上限；仅当 MaxBackground 为 -1 时，DefaultBackground 或模型覆盖值才允许为 -1。
//   - 幂等约定：后台超时为 0（禁止转后台）且有副作用的工具必须自行保证幂等（例如使用去重 ID），
//     因为前台超时或突发思考取消时引擎不等待协程退出，结果会标注「副作用不确定」。
type ToolTimeoutPolicy struct {
	// DefaultForeground 是未覆盖时的默认前台等待时长；0 表示立即转后台。
	DefaultForeground time.Duration `json:"default_foreground"`
	// MaxForeground 是允许模型覆盖的前台超时上限。
	MaxForeground time.Duration `json:"max_foreground"`
	// DefaultBackground 是未覆盖时的默认后台运行时长；0 表示禁止转后台，-1 表示不限时。
	DefaultBackground time.Duration `json:"default_background"`
	// MaxBackground 是允许模型覆盖的后台超时上限；0 表示禁止转后台，-1 表示不限时。
	MaxBackground time.Duration `json:"max_background"`
}

// ValidateToolTimeoutPolicy 校验 [ToolTimeoutPolicy] 是否满足所有前后台超时约束。
func ValidateToolTimeoutPolicy(p ToolTimeoutPolicy) error {
	if p.DefaultForeground < 0 || p.MaxForeground < 0 {
		return fmt.Errorf("%w: foreground timeout must be >= 0", ErrInvalidConfig)
	}
	if p.DefaultBackground < BackgroundTimeoutUnlimited || p.MaxBackground < BackgroundTimeoutUnlimited {
		return fmt.Errorf("%w: background timeout must be >= 0 or -1", ErrInvalidConfig)
	}
	if p.DefaultForeground == 0 && p.DefaultBackground == 0 {
		return fmt.Errorf("%w: foreground and background timeout cannot both be 0", ErrInvalidConfig)
	}
	if p.DefaultForeground > p.MaxForeground {
		return fmt.Errorf("%w: default foreground timeout %s exceeds max %s", ErrInvalidConfig, p.DefaultForeground, p.MaxForeground)
	}
	if bgExceeds(p.DefaultBackground, p.MaxBackground) {
		return fmt.Errorf("%w: default background timeout %s exceeds max %s", ErrInvalidConfig, formatTimeoutValue(p.DefaultBackground), formatTimeoutLimit(p.MaxBackground))
	}
	return nil
}

// foregroundOnlyPolicy 构造仅允许前台执行的工具超时策略。
func foregroundOnlyPolicy(fg time.Duration) *ToolTimeoutPolicy {
	return &ToolTimeoutPolicy{
		DefaultForeground: fg,
		MaxForeground:     fg,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
}

// defaultExternalToolPolicy 基于 ActionTimeout 生成未声明策略的外部/MCP 工具兼容默认值。
//
// ActionTimeout 继续作为前台默认与上限；后台默认 10 分钟、上限 30 分钟（不小于前台超时）。
func defaultExternalToolPolicy(actionTimeout time.Duration) ToolTimeoutPolicy {
	bgDef := defaultExternalBackgroundTimeout
	if actionTimeout > bgDef {
		bgDef = actionTimeout
	}
	bgMax := defaultExternalMaxBackgroundTimeout
	if bgDef > bgMax {
		bgMax = bgDef
	}
	return ToolTimeoutPolicy{
		DefaultForeground: actionTimeout,
		MaxForeground:     actionTimeout,
		DefaultBackground: bgDef,
		MaxBackground:     bgMax,
	}
}

// bgExceeds 判断后台超时 value 是否超过上限 max（-1 视为无穷大）。
func bgExceeds(value, maxVal time.Duration) bool {
	if maxVal == BackgroundTimeoutUnlimited {
		return false
	}
	if value == BackgroundTimeoutUnlimited {
		return true
	}
	return value > maxVal
}

// formatTimeoutValue 把后台超时时长格式化为可读文本。
func formatTimeoutValue(d time.Duration) string {
	if d == BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	return d.String()
}

// formatTimeoutLimit 把后台超时上限格式化为可读文本。
func formatTimeoutLimit(d time.Duration) string {
	if d == BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	if d == 0 {
		return "0(disabled)"
	}
	return d.String()
}

// resolvedToolCall 保存解析并剥离超时控制参数后的调用与有效超时。
type resolvedToolCall struct {
	// call 是已剥离 foreground_timeout / background_timeout 的干净工具调用。
	call ToolCall
	// fg 是本次生效的前台超时时长（>=0）。
	fg time.Duration
	// bg 是本次生效的后台超时时长（>=0 或 -1）。
	bg time.Duration
}

// resolveToolCall 从工具调用参数中解析可选的超时覆盖值并校验上限。
//
// 若工具自身的 InputSchema 已定义 foreground_timeout 或 background_timeout，该字段视为工具自己的参数，
// 不作为引擎控制字段解析或剥离。校验通过后，会将控制字段从传给底层工具的 JSON 参数中剥离。
func resolveToolCall(call ToolCall, spec ToolSpec, policy ToolTimeoutPolicy) (resolvedToolCall, error) {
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
	if schemaDeclaresProperty(spec.InputSchema, paramForegroundTimeout) {
		fg = policy.DefaultForeground
	} else {
		fg, fgChanged, err = extractForegroundOverride(obj, policy)
		if err != nil {
			return resolvedToolCall{}, err
		}
	}
	if schemaDeclaresProperty(spec.InputSchema, paramBackgroundTimeout) {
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
		return resolvedToolCall{}, fmt.Errorf("%s and %s cannot both be 0", paramForegroundTimeout, paramBackgroundTimeout)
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
func extractForegroundOverride(obj map[string]json.RawMessage, policy ToolTimeoutPolicy) (fg time.Duration, changed bool, err error) {
	raw, ok := obj[paramForegroundTimeout]
	if !ok {
		return policy.DefaultForeground, false, nil
	}
	delete(obj, paramForegroundTimeout)
	if isJSONNull(raw) {
		return policy.DefaultForeground, true, nil
	}
	d, err := parseTimeoutValue(raw)
	if err != nil {
		return 0, true, fmt.Errorf("invalid %s: %w", paramForegroundTimeout, err)
	}
	if d < 0 {
		return 0, true, fmt.Errorf("%s must be >= 0 (got %s)", paramForegroundTimeout, d)
	}
	if d > policy.MaxForeground {
		return 0, true, fmt.Errorf("%s %s exceeds max %s", paramForegroundTimeout, d, policy.MaxForeground)
	}
	return d, true, nil
}

// extractBackgroundOverride 提取、剥离并校验可选的后台超时覆盖值。
func extractBackgroundOverride(obj map[string]json.RawMessage, policy ToolTimeoutPolicy) (bg time.Duration, changed bool, err error) {
	raw, ok := obj[paramBackgroundTimeout]
	if !ok {
		return policy.DefaultBackground, false, nil
	}
	delete(obj, paramBackgroundTimeout)
	if isJSONNull(raw) {
		return policy.DefaultBackground, true, nil
	}
	d, err := parseTimeoutValue(raw)
	if err != nil {
		return 0, true, fmt.Errorf("invalid %s: %w", paramBackgroundTimeout, err)
	}
	if d < BackgroundTimeoutUnlimited {
		return 0, true, fmt.Errorf("%s must be >= 0 or -1 (got %s)", paramBackgroundTimeout, d)
	}
	if bgExceeds(d, policy.MaxBackground) {
		return 0, true, fmt.Errorf("%s %s exceeds max %s", paramBackgroundTimeout, formatTimeoutValue(d), formatTimeoutLimit(policy.MaxBackground))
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
			return BackgroundTimeoutUnlimited, nil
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
		return BackgroundTimeoutUnlimited, nil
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

// injectTimeoutSchema 在工具 InputSchema 中补充引擎支持的超时覆盖参数说明。
//
// 不修改原始 InputSchema 切片；仅在 MaxBackground != 0 时注入 background_timeout。
func injectTimeoutSchema(spec ToolSpec, policy ToolTimeoutPolicy) ToolSpec {
	schema := map[string]any{"type": "object", "properties": map[string]any{}}
	if len(spec.InputSchema) > 0 {
		var parsed map[string]any
		if err := json.Unmarshal(spec.InputSchema, &parsed); err == nil && parsed != nil {
			schema = parsed
		}
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || props == nil {
		props = map[string]any{}
		schema["properties"] = props
	}
	if _, exists := props[paramForegroundTimeout]; !exists {
		props[paramForegroundTimeout] = map[string]any{
			"type":        "string",
			"description": fmt.Sprintf("Optional foreground timeout override (Go duration like 5s/2m, or seconds; 0 starts in background). Default: %s, max: %s.", policy.DefaultForeground, policy.MaxForeground),
		}
	}
	if policy.MaxBackground != 0 {
		if _, exists := props[paramBackgroundTimeout]; !exists {
			props[paramBackgroundTimeout] = map[string]any{
				"type":        "string",
				"description": fmt.Sprintf("Optional background timeout override counted from background handoff (Go duration, 0 disables background, -1 unlimited). Default: %s, max: %s.", formatTimeoutValue(policy.DefaultBackground), formatTimeoutLimit(policy.MaxBackground)),
			}
		}
	}
	if raw, err := json.Marshal(schema); err == nil {
		spec.InputSchema = raw
	}
	return spec
}
