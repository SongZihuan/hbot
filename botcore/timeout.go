package botcore

import (
	"encoding/json"
	"fmt"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

const (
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

// validateToolTimeoutPolicy 校验 [llmcontract.ToolTimeoutPolicy] 是否满足所有前后台超时约束。
func validateToolTimeoutPolicy(p llmcontract.ToolTimeoutPolicy) error {
	if p.DefaultForeground < 0 || p.MaxForeground < 0 {
		return fmt.Errorf("%w: foreground timeout must be >= 0", ErrInvalidConfig)
	}
	if p.DefaultBackground < llmcontract.BackgroundTimeoutUnlimited || p.MaxBackground < llmcontract.BackgroundTimeoutUnlimited {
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
func foregroundOnlyPolicy(fg time.Duration) *llmcontract.ToolTimeoutPolicy {
	return &llmcontract.ToolTimeoutPolicy{
		DefaultForeground: fg,
		MaxForeground:     fg,
		DefaultBackground: 0,
		MaxBackground:     0,
	}
}

// defaultExternalToolPolicy 基于 ActionTimeout 生成未声明策略的外部/MCP 工具兼容默认值。
//
// ActionTimeout 继续作为前台默认与上限；后台默认 10 分钟、上限 30 分钟（不小于前台超时）。
func defaultExternalToolPolicy(actionTimeout time.Duration) llmcontract.ToolTimeoutPolicy {
	bgDef := defaultExternalBackgroundTimeout
	if actionTimeout > bgDef {
		bgDef = actionTimeout
	}
	bgMax := defaultExternalMaxBackgroundTimeout
	if bgDef > bgMax {
		bgMax = bgDef
	}
	return llmcontract.ToolTimeoutPolicy{
		DefaultForeground: actionTimeout,
		MaxForeground:     actionTimeout,
		DefaultBackground: bgDef,
		MaxBackground:     bgMax,
	}
}

// bgExceeds 判断后台超时 value 是否超过上限 maxVal（-1 视为无穷大）。
func bgExceeds(value, maxVal time.Duration) bool {
	if maxVal == llmcontract.BackgroundTimeoutUnlimited {
		return false
	}
	if value == llmcontract.BackgroundTimeoutUnlimited {
		return true
	}
	return value > maxVal
}

// formatTimeoutValue 把后台超时时长格式化为可读文本。
func formatTimeoutValue(d time.Duration) string {
	if d == llmcontract.BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	return d.String()
}

// formatTimeoutLimit 把后台超时上限格式化为可读文本。
func formatTimeoutLimit(d time.Duration) string {
	if d == llmcontract.BackgroundTimeoutUnlimited {
		return "unlimited(-1)"
	}
	if d == 0 {
		return "0(disabled)"
	}
	return d.String()
}

// injectTimeoutSchema 在工具 InputSchema 中补充引擎支持的超时覆盖参数说明。
//
// 不修改原始 InputSchema 切片；仅在 MaxBackground != 0 时注入 background_timeout。
func injectTimeoutSchema(spec llmcontract.ToolSpec, policy llmcontract.ToolTimeoutPolicy) llmcontract.ToolSpec {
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
