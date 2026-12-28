package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/hbot/internal/config"
	"github.com/SongZihuan/hbot/hbot/internal/host"
	"github.com/SongZihuan/hbot/hbot/internal/startermcp"
	"github.com/SongZihuan/hbot/hbot/internal/vault"
	"github.com/SongZihuan/hbot/telegram"
)

// Version is injected at build time or defaults to dev.
const Version = "0.2.0-dev"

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

func buildLLMConfig(v *vault.Vault, botID string, lc config.LLMConfig) (botcore.LLMConfig, error) {
	provider := strings.ToLower(strings.TrimSpace(lc.Provider))
	inj, err := v.BearerInjector(botID, lc.VaultScope)
	if provider == "anthropic" {
		inj, err = v.HeaderInjector(botID, lc.VaultScope, "X-Api-Key")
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

// RunOptions configures an embedded or daemonized host run.
type RunOptions struct {
	HomeDir    string
	ConfigPath string
	LogWriter  io.Writer
	OnReady    func(botIDs []string)
}

// Run starts all configured bots and blocks until ctx is cancelled.
func Run(ctx context.Context, homeOverride, configOverride string) error {
	return RunWithOptions(ctx, RunOptions{
		HomeDir:    homeOverride,
		ConfigPath: configOverride,
	})
}

// RunWithOptions starts all configured bots with customizable log output and readiness hook.
func RunWithOptions(ctx context.Context, opts RunOptions) error {
	cfg, err := config.Load(opts.HomeDir, opts.ConfigPath)
	if err != nil {
		return err
	}
	v, err := vault.Open(cfg.HomeDir)
	if err != nil {
		return err
	}
	logOut := opts.LogWriter
	if logOut == nil {
		logOut = os.Stderr
	}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	mgr := host.NewManager()

	for _, bc := range cfg.Bots {
		llmCfg, err := buildLLMConfig(v, bc.ID, bc.LLM)
		if err != nil {
			return fmt.Errorf("app: bot %q llm credential (%s): %w", bc.ID, bc.LLM.VaultScope, err)
		}
		var triageCfg *botcore.LLMConfig
		if bc.TriageLLM != nil {
			tc, err := buildLLMConfig(v, bc.ID, *bc.TriageLLM)
			if err != nil {
				return fmt.Errorf("app: bot %q triage llm credential (%s): %w", bc.ID, bc.TriageLLM.VaultScope, err)
			}
			triageCfg = &tc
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
		botDir := cfg.BotDir(bc.ID)

		// Mount replaceable starter MCP servers (notes, workboard, clock).
		if bc.Starter.NotesEnabled() {
			notesSrv, err := startermcp.NewNotes(filepath.Join(botDir, "memory"))
			if err != nil {
				return fmt.Errorf("app: bot %q init notes: %w", bc.ID, err)
			}
			opts = append(opts, botcore.WithEmbeddedMCP("notes", notesSrv))
		}
		if bc.Starter.WorkboardEnabled() {
			wbSrv, err := startermcp.NewWorkboard(filepath.Join(botDir, "workboard.json"))
			if err != nil {
				return fmt.Errorf("app: bot %q init workboard: %w", bc.ID, err)
			}
			opts = append(opts, botcore.WithEmbeddedMCP("workboard", wbSrv))
		}
		if bc.Starter.ClockEnabled() {
			clockSrv, err := startermcp.NewClock(filepath.Join(botDir, "clock.json"))
			if err != nil {
				return fmt.Errorf("app: bot %q init clock: %w", bc.ID, err)
			}
			opts = append(opts, botcore.WithEmbeddedMCP("clock", clockSrv))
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

		defaultHooks := make([]botcore.HookSpec, 0, len(bc.Hooks))
		for _, hc := range bc.Hooks {
			argsRaw := json.RawMessage(`{}`)
			if len(hc.Args) > 0 {
				if raw, err := json.Marshal(hc.Args); err == nil {
					argsRaw = raw
				}
			}
			defaultHooks = append(defaultHooks, botcore.HookSpec{
				ID:           hc.ID,
				Slot:         botcore.HookSlot(hc.Slot),
				Tool:         hc.Tool,
				ArgsTemplate: argsRaw,
				Order:        hc.Order,
				TimeoutMs:    hc.TimeoutMs,
				MaxBytes:     hc.MaxBytes,
			})
		}

		inst, err := botcore.New(botcore.Config{
			BotID:            bc.ID,
			DataDir:          botDir,
			SystemPrompt:     bc.SystemPrompt,
			MaxSteps:         bc.MaxSteps,
			MaxTokens:        bc.MaxTokens,
			TimelineLimit:    bc.TimelineLimit,
			CompactThreshold: bc.CompactThreshold,
			PollInterval:     pollInterval,
			DisableSelfMount: bc.DisableSelfMount,
			DefaultHooks:     defaultHooks,
			LLM:              llmCfg,
			TriageLLM:        triageCfg,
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
			"provider", llmCfg.Provider,
			"model", llmCfg.Model,
			"triage_enabled", triageCfg != nil,
			"notes", bc.Starter.NotesEnabled(),
			"workboard", bc.Starter.WorkboardEnabled(),
			"clock", bc.Starter.ClockEnabled(),
			"telegram", bc.Telegram.Enabled,
			"endpoints", len(bc.Endpoints),
		)
	}

	if err := mgr.StartAll(ctx); err != nil {
		_ = mgr.StopAll()
		return err
	}
	if opts.OnReady != nil {
		opts.OnReady(mgr.ListIDs())
	}
	<-ctx.Done()
	return mgr.StopAll()
}

// HookList lists persisted lifecycle hooks for botID offline.
func HookList(ctx context.Context, homeOverride, configOverride, botID string) ([]botcore.HookSpec, error) {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return nil, err
	}
	botDir := (&config.Config{HomeDir: homeDir}).BotDir(botID)
	return botcore.ListSavedHooks(ctx, botID, botDir)
}

// HookDelete deletes a persisted lifecycle hook by ID for botID offline.
func HookDelete(ctx context.Context, homeOverride, configOverride, botID, hookID string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	botDir := (&config.Config{HomeDir: homeDir}).BotDir(botID)
	return botcore.DeleteSavedHook(ctx, botID, botDir, hookID)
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
