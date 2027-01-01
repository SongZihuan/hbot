package botruntime

import (
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/secret"
	"github.com/gofrs/flock"
)

type activeBot struct {
	id        string
	instance  *botcore.Instance
	lock      *flock.Flock
	startedAt time.Time
}

// secretValues collects decrypted credential values for botID so event logs can redact them.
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

func buildLLMConfig(s *secret.Service, botID string, lc config.LLMConfig) (botcore.LLMConfig, error) {
	provider := strings.ToLower(strings.TrimSpace(lc.Provider))
	inj, err := s.BearerInjector(botID, lc.SecretScope)
	if provider == "anthropic" {
		inj, err = s.HeaderInjector(botID, lc.SecretScope, "X-Api-Key")
	}
	if err != nil {
		return botcore.LLMConfig{}, err
	}
	return botcore.LLMConfig{
		Provider:     provider,
		Model:        lc.Model,
		BaseURL:      lc.BaseURL,
		WireMode:     lc.WireMode,
		MaxTokens:    lc.MaxTokens,
		AuthInjector: inj,
	}, nil
}

// buildBotInstance 按当前密钥装配单个 botcore 实例。
//
// 缺 LLM / Telegram / 端点密钥，或 Telegram 客户端初始化（含 getMe）失败时返回错误。
func (r *Runtime) buildBotInstance(bc config.BotConfig) (*botcore.Instance, error) {
	llmCfg, err := buildLLMConfig(r.secrets, bc.ID, bc.LLM)
	if err != nil {
		return nil, fmt.Errorf("botruntime: bot %q llm credential (%s): %w", bc.ID, bc.LLM.SecretScope, err)
	}
	pollInterval := 2 * time.Second
	if bc.PollInterval != "" {
		if d, err := time.ParseDuration(bc.PollInterval); err == nil {
			pollInterval = d
		}
	}

	opts := []botcore.Option{botcore.WithLogger(r.logger)}
	epOpts, err := r.buildEndpoints(bc)
	if err != nil {
		return nil, err
	}
	opts = append(opts, epOpts...)

	if bc.Telegram.Enabled {
		tgOpt, err := r.buildTelegramOption(bc)
		if err != nil {
			return nil, err
		}
		opts = append(opts, tgOpt)
	}

	if bc.IRC.Enabled {
		ircOpt, err := r.buildIRCOption(bc)
		if err != nil {
			return nil, err
		}
		opts = append(opts, ircOpt)
	}

	inst, err := botcore.New(botcore.Config{
		BotID:              bc.ID,
		DataDir:            r.cfg.BotDir(bc.ID),
		SystemPrompt:       bc.SystemPrompt,
		TimelineLimit:      bc.TimelineLimit,
		CompactThreshold:   bc.CompactThreshold,
		PollInterval:       pollInterval,
		LLM:                llmCfg,
		EventLogDisabled:   bc.EventLogDisabled,
		EventLogRetainDays: bc.EventLogRetainDays,
		EventLogSecrets:    secretValues(r.secrets, bc.ID),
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
