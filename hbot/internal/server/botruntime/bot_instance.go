package botruntime

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
)

const (
	// maxPanicValueBytes 限制 panic 值格式化后的最大字节数，避免日志过长。
	maxPanicValueBytes = 512
	// maxPanicStackBytes 限制捕获调用栈的最大字节数，避免日志过长。
	maxPanicStackBytes = 4096
)

// secretValues 收集指定 Bot 的全部明文凭据值，供运行日志做脱敏替换。
func secretValues(s *secret.Service, botID string) []string {
	names := s.ListNames(botID)
	out := make([]string, 0, len(names))
	for _, name := range names {
		val, err := s.Get(botID, name)
		if err != nil || strings.TrimSpace(val) == "" {
			continue
		}
		out = append(out, val)
	}
	return out
}

// buildLLMConfig 按 LLM 配置组装 [botcore.LLMConfig] 并绑定发请求时替换密钥的注入器。
//
// 不对缺失的 `llm.api_key` 回退到默认密钥名；解析到的密钥值会记入 tracker 供运行日志脱敏。
func buildLLMConfig(s *secret.Service, botID string, lc config.LLMConfig, tracker *secretTracker) (botcore.LLMConfig, error) {
	provider := strings.ToLower(strings.TrimSpace(lc.Provider))
	if strings.TrimSpace(lc.APIKey) == "" {
		return botcore.LLMConfig{}, fmt.Errorf("llm.api_key is required")
	}
	resolve := newSecretResolver(s, botID, tracker)
	if val, err := resolve(lc.APIKey); err != nil {
		return botcore.LLMConfig{}, err
	} else if strings.TrimSpace(val) == "" {
		return botcore.LLMConfig{}, fmt.Errorf("resolved llm.api_key is empty")
	}
	baseURL := strings.TrimSpace(lc.BaseURL)
	if baseURL == "" {
		switch provider {
		case "openai":
			baseURL = "https://api.openai.com"
		case "anthropic":
			baseURL = "https://api.anthropic.com"
		}
	}
	origin, err := parseURLOrigin(baseURL)
	if err != nil {
		return botcore.LLMConfig{}, err
	}
	header, prefix := "Authorization", "Bearer "
	if provider == "anthropic" {
		header, prefix = "X-Api-Key", ""
	}
	return botcore.LLMConfig{
		Provider:  provider,
		Model:     lc.Model,
		BaseURL:   lc.BaseURL,
		WireMode:  lc.WireMode,
		MaxTokens: lc.MaxTokens,
		AuthInjector: &llmAuthInjector{
			origin:  origin,
			header:  header,
			prefix:  prefix,
			tmpl:    lc.APIKey,
			resolve: resolve,
		},
	}, nil
}

// buildBotInstance 按当前密钥装配单个 [botcore.Instance]。
//
// 缺引用密钥、缺 `llm.api_key`，或 Telegram 客户端初始化（含 getMe）失败时返回错误。
func (r *Runtime) buildBotInstance(bc config.BotConfig) (*botcore.Instance, error) {
	refs, err := config.ExtractSecretRefs(bc)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q secret refs: %w", bc.ID, err)
	}
	if missing := missingSecrets(r.secrets, bc.ID, refs); len(missing) > 0 {
		return nil, fmt.Errorf("botruntime: bot %q missing referenced secrets: %s", bc.ID, strings.Join(missing, ", "))
	}
	tracker := newSecretTracker()
	llmCfg, err := buildLLMConfig(r.secrets, bc.ID, bc.LLM, tracker)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q llm credential: %w", bc.ID, err)
	}
	pollInterval := 2 * time.Second
	if bc.PollInterval != "" {
		if d, err := time.ParseDuration(bc.PollInterval); err == nil {
			pollInterval = d
		}
	}

	opts := []botcore.Option{botcore.WithLogger(r.logger)}
	epOpts, err := r.buildEndpoints(bc, tracker)
	if err != nil {
		return nil, err
	}
	opts = append(opts, epOpts...)

	if bc.Telegram.Enabled {
		tgOpt, err := r.buildTelegramOption(bc, tracker)
		if err != nil {
			return nil, err
		}
		opts = append(opts, tgOpt)
	}

	if bc.IRC.Enabled {
		ircOpt, err := r.buildIRCOption(bc, tracker)
		if err != nil {
			return nil, err
		}
		opts = append(opts, ircOpt)
	}

	inst, err := botcore.New(botcore.Config{
		BotID:             bc.ID,
		DataDir:           r.cfg.BotDir(bc.ID),
		SystemPrompt:      bc.SystemPrompt,
		TimelineLimit:     bc.TimelineLimit,
		CompactThreshold:  bc.CompactThreshold,
		PollInterval:      pollInterval,
		LLM:               llmCfg,
		RunLogDisabled:    bc.RunLogDisabled,
		RunLogRetainDays:  bc.RunLogRetainDays,
		RunLogSecretsFunc: func() []string { return tracker.snapshot(secretValues(r.secrets, bc.ID)) },
	}, opts...)
	if err != nil {
		return nil, fmt.Errorf("botruntime: create bot %q: %w", bc.ID, err)
	}
	r.logger.Info("botruntime: bot configured",
		"bot_id", bc.ID,
		"provider", llmCfg.Provider,
		"model", llmCfg.Model,
		"telegram", bc.Telegram.Enabled,
		"irc", bc.IRC.Enabled,
		"endpoints", len(bc.Endpoints),
	)
	return inst, nil
}

// serveBotInstance 装配 [botcore.Instance] 并在子协程中受保护地调用其 Serve，在 Ready 通道关闭后回调 onReady。
//
// 子协程内的 panic 会被捕获并转换为普通错误返回给 [botService.Serve]，由外层按是否已 Ready 决定停止重试或交给 suture 退避重启。
func (r *Runtime) serveBotInstance(ctx context.Context, bc config.BotConfig, onReady func()) error {
	inst, err := r.buildBotInstance(bc)
	if err != nil {
		return permanentBotError{err: err}
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- recoverBotServe(bc.ID, func() error {
			return inst.Serve(ctx)
		})
	}()
	select {
	case <-inst.Ready():
		onReady()
		if err := <-errCh; err != nil {
			return fmt.Errorf("botruntime: bot %q serve: %w", bc.ID, err)
		}
		return nil
	case err := <-errCh:
		// 防止 inst.Serve 关闭 Ready 后紧接着报错或 panic 时因 select 随机选中 errCh 而漏调 onReady。
		select {
		case <-inst.Ready():
			onReady()
			if err != nil {
				return fmt.Errorf("botruntime: bot %q serve: %w", bc.ID, err)
			}
			return nil
		default:
		}
		if err != nil {
			return fmt.Errorf("botruntime: start bot %q: %w", bc.ID, err)
		}
		return nil
	}
}

// recoverBotServe 在子协程内执行 fn，捕获其中的 panic 并转为带值与截断调用栈的错误。
//
// fn（如 [botcore.Instance.Serve]）自身的 defer 会在 panic 展开时先释放已打开的运行时资源；
// 转为普通错误返回后由外层释放单实例文件锁。
func recoverBotServe(botID string, fn func() error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = newBotPanicError(botID, rec, capturePanicStack())
		}
	}()
	return fn()
}

// capturePanicStack 捕获当前协程调用栈并按 [maxPanicStackBytes] 截断，优先在换行处收口。
func capturePanicStack() string {
	buf := make([]byte, maxPanicStackBytes+1)
	n := runtime.Stack(buf, false)
	if n <= maxPanicStackBytes {
		return string(buf[:n])
	}
	trimmed := buf[:maxPanicStackBytes]
	if idx := strings.LastIndexByte(string(trimmed), '\n'); idx >= 0 {
		return string(trimmed[:idx]) + "\n...(truncated)"
	}
	return truncatePanicText(string(trimmed), maxPanicStackBytes)
}

// truncatePanicText 按 UTF-8 字符边界将 s 截断到不超过 maxBytes 字节并附加截断标记。
func truncatePanicText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "...(truncated)"
}

// newBotPanicError 构造包含截断后 panic 值与调用栈信息的错误。
func newBotPanicError(botID string, rec any, stack string) error {
	val := truncatePanicText(fmt.Sprint(rec), maxPanicValueBytes)
	return fmt.Errorf("botruntime: bot %q panicked: %s\n%s", botID, val, stack)
}
