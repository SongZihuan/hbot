package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/config"
	"github.com/SongZihuan/hbot/hbot/internal/host"
	"github.com/SongZihuan/hbot/hbot/internal/vault"
	"github.com/SongZihuan/hbot/telegram"
)

// Version is injected at build time or defaults to dev.
const Version = "0.1.0-dev"

// Init initializes ~/.hbot/ and writes default config.yaml.
func Init(homeOverride, configOverride string, force bool) (string, error) {
	homeDir, configPath, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return "", err
	}
	if err := config.SaveDefault(homeDir, configPath, force); err != nil {
		return "", err
	}
	return configPath, nil
}

// Validate loads and validates configuration without starting any bot.
func Validate(homeOverride, configOverride string) (*config.Config, error) {
	return config.Load(homeOverride, configOverride)
}

// Run starts all configured bots and blocks until ctx is cancelled.
func Run(ctx context.Context, homeOverride, configOverride string) error {
	cfg, err := config.Load(homeOverride, configOverride)
	if err != nil {
		return err
	}
	v, err := vault.Open(cfg.HomeDir)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	mgr := host.NewManager()

	for _, bc := range cfg.Bots {
		provider := strings.ToLower(strings.TrimSpace(bc.LLM.Provider))
		var llmInjErr error
		llmInj, llmInjErr := v.BearerInjector(bc.ID, bc.LLM.VaultScope)
		if provider == "anthropic" {
			llmInj, llmInjErr = v.HeaderInjector(bc.ID, bc.LLM.VaultScope, "X-Api-Key")
		}
		if llmInjErr != nil {
			return fmt.Errorf("app: bot %q llm credential (%s): %w", bc.ID, bc.LLM.VaultScope, llmInjErr)
		}
		pollInterval := 2 * time.Second
		if bc.PollInterval != "" {
			if d, err := time.ParseDuration(bc.PollInterval); err == nil {
				pollInterval = d
			}
		}

		opts := []botcore.Option{
			botcore.WithLogger(logger),
		}
		for _, ep := range bc.Endpoints {
			epCfg := botcore.EndpointConfig{
				ID:      ep.ID,
				Kind:    botcore.EndpointKind(ep.Kind),
				URL:     ep.URL,
				Command: ep.Command,
				Args:    ep.Args,
			}
			if ep.VaultScope != "" {
				inj, err := v.HeaderInjector(bc.ID, ep.VaultScope, ep.AuthHeader)
				if err != nil {
					return fmt.Errorf("app: bot %q endpoint %q credential (%s): %w", bc.ID, ep.ID, ep.VaultScope, err)
				}
				epCfg.AuthInjector = inj
			}
			opts = append(opts, botcore.WithEndpoint(epCfg))
		}

		if bc.Telegram.Enabled {
			tgToken, err := v.Get(bc.ID, bc.Telegram.VaultScope)
			if err != nil {
				return fmt.Errorf("app: bot %q telegram credential (%s): %w", bc.ID, bc.Telegram.VaultScope, err)
			}
			tgSrv, err := telegram.New(telegram.Config{
				BotToken:       tgToken,
				AllowedChatIDs: bc.Telegram.AllowedChatIDs,
				APIBaseURL:     bc.Telegram.APIBaseURL,
				Logger:         logger,
			})
			if err != nil {
				return fmt.Errorf("app: bot %q init telegram: %w", bc.ID, err)
			}
			opts = append(opts, botcore.WithEmbeddedMCP("telegram", tgSrv))
		}

		botDir := cfg.BotDir(bc.ID)
		inst, err := botcore.New(botcore.Config{
			BotID:        bc.ID,
			DataDir:      botDir,
			SystemPrompt: bc.SystemPrompt,
			MaxSteps:     bc.MaxSteps,
			MaxTokens:    bc.MaxTokens,
			PollInterval: pollInterval,
			LLM: botcore.LLMConfig{
				Provider:     strings.ToLower(strings.TrimSpace(bc.LLM.Provider)),
				Model:        bc.LLM.Model,
				BaseURL:      bc.LLM.BaseURL,
				WireMode:     bc.LLM.WireMode,
				MaxTokens:    bc.LLM.MaxTokens,
				AuthInjector: llmInj,
			},
		}, opts...)
		if err != nil {
			_ = mgr.StopAll()
			return fmt.Errorf("app: create bot %q: %w", bc.ID, err)
		}
		if err := mgr.Register(bc.ID, botDir, inst); err != nil {
			_ = inst.Close()
			_ = mgr.StopAll()
			return err
		}
		logger.Info("app: bot configured",
			"bot_id", bc.ID,
			"provider", provider,
			"model", bc.LLM.Model,
			"telegram", bc.Telegram.Enabled,
			"endpoints", len(bc.Endpoints),
		)
	}

	if err := mgr.StartAll(ctx); err != nil {
		_ = mgr.StopAll()
		return err
	}
	<-ctx.Done()
	return mgr.StopAll()
}

// VaultSet stores a secret in the vault for (botID, scope).
func VaultSet(homeOverride, configOverride, botID, scope, secret string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	v, err := vault.Open(homeDir)
	if err != nil {
		return err
	}
	return v.Set(botID, scope, secret)
}

// VaultList lists credential scope names stored for botID.
func VaultList(homeOverride, configOverride, botID string) ([]string, error) {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return nil, err
	}
	v, err := vault.Open(homeDir)
	if err != nil {
		return nil, err
	}
	return v.List(botID), nil
}

// VaultDelete removes a credential from the vault.
func VaultDelete(homeOverride, configOverride, botID, scope string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	v, err := vault.Open(homeDir)
	if err != nil {
		return err
	}
	return v.Delete(botID, scope)
}

// ExportBundle exports a bot's light state bundle to outPath.
func ExportBundle(homeOverride, configOverride, botID, outPath string) error {
	cfg, err := config.Load(homeOverride, configOverride)
	if err != nil {
		return err
	}
	return host.ExportBundle(cfg.BotDir(botID), outPath)
}

// ImportBundle imports a bot's light state bundle from inPath.
func ImportBundle(homeOverride, configOverride, botID, inPath string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	target := (&config.Config{HomeDir: homeDir}).BotDir(botID)
	return host.ImportBundle(inPath, target)
}
