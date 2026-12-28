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
	"sync"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	"github.com/SongZihuan/hbot/clock"
	"github.com/SongZihuan/hbot/hbot/internal/server/bots"
	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/SongZihuan/hbot/notes"
	"github.com/SongZihuan/hbot/secret"
	"github.com/SongZihuan/hbot/telegram"
	"github.com/SongZihuan/hbot/workboard"
)

// Version is injected at build time or defaults to dev.
const Version = "0.2.0-dev"

// BotInfo summarizes a configured bot and its live runtime status.
type BotInfo struct {
	ID        string    `json:"id"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
}

// RunOptions configures an embedded or daemonized host run.
type RunOptions struct {
	HomeDir    string
	ConfigPath string
	LogWriter  io.Writer
	OnReady    func(botIDs []string)
}

// App is the stateful server assembly controller managing config, secrets, and 1..N bots.
type App struct {
	cfg     *config.Config
	secrets *secret.Service
	mgr     *bots.Manager
	logger  *slog.Logger

	mu      sync.Mutex
	runCtx  context.Context
	botCfgs map[string]config.BotConfig
	started bool
	stopped bool
}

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

// OpenSecretStore loads or initializes keys and opens <homeDir>/data/secret.db.
func OpenSecretStore(homeDir string) (*secret.Service, error) {
	masterKey, privKey, err := config.EnsureSecretKeys(homeDir)
	if err != nil {
		return nil, err
	}
	return secret.NewService(secret.Config{
		DBPath:     filepath.Join(homeDir, "data", "secret.db"),
		MasterKey:  masterKey,
		PrivateKey: privKey,
	})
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

// New creates a stateful App without starting any bot instances yet.
func New(opts RunOptions) (*App, error) {
	cfg, err := config.Load(opts.HomeDir, opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	secrets, err := OpenSecretStore(cfg.HomeDir)
	if err != nil {
		return nil, err
	}
	logOut := opts.LogWriter
	if logOut == nil {
		logOut = os.Stderr
	}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	botCfgs := make(map[string]config.BotConfig, len(cfg.Bots))
	for _, bc := range cfg.Bots {
		botCfgs[bc.ID] = bc
	}
	return &App{
		cfg:     cfg,
		secrets: secrets,
		mgr:     bots.NewManager(),
		logger:  logger,
		botCfgs: botCfgs,
	}, nil
}

// Config returns the resolved server configuration.
func (a *App) Config() *config.Config { return a.cfg }

// Secrets returns the opened encrypted SQLite secret store.
func (a *App) Secrets() *secret.Service { return a.secrets }

func (a *App) buildBotInstance(bc config.BotConfig) (*botcore.Instance, error) {
	llmCfg, err := buildLLMConfig(a.secrets, bc.ID, bc.LLM)
	if err != nil {
		return nil, fmt.Errorf("app: bot %q llm credential (%s): %w", bc.ID, bc.LLM.SecretScope, err)
	}
	var triageCfg *botcore.LLMConfig
	if bc.TriageLLM != nil {
		tc, err := buildLLMConfig(a.secrets, bc.ID, *bc.TriageLLM)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q triage llm credential (%s): %w", bc.ID, bc.TriageLLM.SecretScope, err)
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
		botcore.WithLogger(a.logger),
	}
	botDir := a.cfg.BotDir(bc.ID)

	if bc.Starter.NotesEnabled() {
		notesSvc, err := notes.NewService(notes.Config{Dir: filepath.Join(botDir, "memory")})
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init notes: %w", bc.ID, err)
		}
		notesSrv, err := notes.NewServer(notesSvc)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init notes mcp: %w", bc.ID, err)
		}
		opts = append(opts, botcore.WithEmbeddedMCP("notes", notesSrv))
	}
	if bc.Starter.WorkboardEnabled() {
		wbSvc, err := workboard.NewService(workboard.Config{Path: filepath.Join(botDir, "workboard.json")})
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init workboard: %w", bc.ID, err)
		}
		wbSrv, err := workboard.NewServer(wbSvc)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init workboard mcp: %w", bc.ID, err)
		}
		opts = append(opts, botcore.WithEmbeddedMCP("workboard", wbSrv))
	}
	if bc.Starter.ClockEnabled() {
		clockSvc, err := clock.NewService(clock.Config{Path: filepath.Join(botDir, "clock.json")})
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init clock: %w", bc.ID, err)
		}
		clockSrv, err := clock.NewServer(clockSvc)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init clock mcp: %w", bc.ID, err)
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
		if ep.SecretScope != "" {
			inj, err := a.secrets.HeaderInjector(bc.ID, ep.SecretScope, ep.AuthHeader)
			if err != nil {
				return nil, fmt.Errorf("app: bot %q endpoint %q credential (%s): %w", bc.ID, ep.ID, ep.SecretScope, err)
			}
			epCfg.AuthInjector = inj
		}
		opts = append(opts, botcore.WithEndpoint(epCfg))
	}

	if bc.Telegram.Enabled {
		tgToken, err := a.secrets.Get(bc.ID, bc.Telegram.SecretScope)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q telegram credential (%s): %w", bc.ID, bc.Telegram.SecretScope, err)
		}
		tgSvc, err := telegram.NewService(telegram.Config{
			BotToken:       tgToken,
			AllowedChatIDs: bc.Telegram.AllowedChatIDs,
			APIBaseURL:     bc.Telegram.APIBaseURL,
			Logger:         a.logger,
		})
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init telegram: %w", bc.ID, err)
		}
		tgSrv, err := telegram.NewServer(tgSvc)
		if err != nil {
			return nil, fmt.Errorf("app: bot %q init telegram mcp: %w", bc.ID, err)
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
		return nil, fmt.Errorf("app: create bot %q: %w", bc.ID, err)
	}
	a.logger.Info("app: bot configured",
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
	return inst, nil
}

// Start registers and starts all configured bots under ctx.
func (a *App) Start(ctx context.Context) error {
	a.mu.Lock()
	if a.started || a.stopped {
		a.mu.Unlock()
		return fmt.Errorf("app: already started or stopped")
	}
	a.started = true
	a.runCtx = ctx
	a.mu.Unlock()

	for _, bc := range a.cfg.Bots {
		inst, err := a.buildBotInstance(bc)
		if err != nil {
			_ = a.mgr.StopAll()
			return err
		}
		if err := a.mgr.Register(bc.ID, a.cfg.BotDir(bc.ID), inst); err != nil {
			_ = inst.Close()
			_ = a.mgr.StopAll()
			return err
		}
	}
	if err := a.mgr.StartAll(ctx); err != nil {
		_ = a.mgr.StopAll()
		return err
	}
	return nil
}

// Stop stops all running bots and closes the secret store.
func (a *App) Stop() error {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	a.mu.Unlock()

	mgrErr := a.mgr.StopAll()
	secErr := a.secrets.Close()
	if mgrErr != nil {
		return mgrErr
	}
	return secErr
}

// ListIDs returns sorted IDs of currently running/registered bots.
func (a *App) ListIDs() []string { return a.mgr.ListIDs() }

// ListBots returns configured bots merged with their live runtime status.
func (a *App) ListBots() []BotInfo {
	live := make(map[string]bots.BotStatus)
	for _, st := range a.mgr.Statuses() {
		live[st.ID] = st
	}
	out := make([]BotInfo, 0, len(a.cfg.Bots))
	for _, bc := range a.cfg.Bots {
		info := BotInfo{
			ID:       bc.ID,
			Provider: bc.LLM.Provider,
			Model:    bc.LLM.Model,
			State:    "stopped",
		}
		if st, ok := live[bc.ID]; ok {
			info.State = st.State
			info.StartedAt = st.StartedAt
			info.LastError = st.LastError
		}
		out = append(out, info)
	}
	return out
}

func (a *App) lookupBotConfig(id string) (config.BotConfig, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	bc, ok := a.botCfgs[id]
	if !ok {
		return config.BotConfig{}, fmt.Errorf("app: unknown bot %q", id)
	}
	return bc, nil
}

// StartBot builds (using latest secrets) and starts a single configured bot.
func (a *App) StartBot(id string) error {
	bc, err := a.lookupBotConfig(id)
	if err != nil {
		return err
	}
	if a.mgr.IsRunning(id) {
		return nil
	}
	a.mu.Lock()
	runCtx := a.runCtx
	stopped := a.stopped
	a.mu.Unlock()
	if stopped {
		return fmt.Errorf("app: server is stopping")
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	// Clear any stale stopped/errored entry before re-registering.
	_ = a.mgr.Stop(id)

	inst, err := a.buildBotInstance(bc)
	if err != nil {
		return err
	}
	if err := a.mgr.Register(bc.ID, a.cfg.BotDir(bc.ID), inst); err != nil {
		_ = inst.Close()
		return err
	}
	if err := a.mgr.Start(runCtx, bc.ID); err != nil {
		_ = a.mgr.Stop(bc.ID)
		return err
	}
	return nil
}

// StopBot stops a single bot instance without affecting sibling bots.
func (a *App) StopBot(id string) error {
	if _, err := a.lookupBotConfig(id); err != nil {
		return err
	}
	return a.mgr.Stop(id)
}

// RestartBot stops a single bot and starts a fresh instance with latest secrets.
func (a *App) RestartBot(id string) error {
	if _, err := a.lookupBotConfig(id); err != nil {
		return err
	}
	if err := a.mgr.Stop(id); err != nil {
		return err
	}
	return a.StartBot(id)
}

// ListHooks lists persisted lifecycle hooks for botID.
func (a *App) ListHooks(ctx context.Context, botID string) ([]botcore.HookSpec, error) {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return nil, err
	}
	return botcore.ListSavedHooks(ctx, botID, a.cfg.BotDir(botID))
}

// DeleteHook deletes a persisted lifecycle hook for botID.
func (a *App) DeleteHook(ctx context.Context, botID, hookID string) error {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return err
	}
	return botcore.DeleteSavedHook(ctx, botID, a.cfg.BotDir(botID), hookID)
}

// ExportBotBundle streams a bot's light state bundle to w. If the bot is running,
// it is stopped briefly for SQLite consistency and restarted afterwards.
func (a *App) ExportBotBundle(botID string, w io.Writer) error {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return err
	}
	wasRunning := a.mgr.IsRunning(botID)
	if wasRunning {
		if err := a.mgr.Stop(botID); err != nil {
			return err
		}
	}
	exportErr := bots.ExportBundleToWriter(a.cfg.BotDir(botID), w)
	if wasRunning {
		if restartErr := a.StartBot(botID); restartErr != nil && exportErr == nil {
			exportErr = restartErr
		}
	}
	return exportErr
}

// ImportBotBundle extracts a streamed light state bundle into botID's directory.
// If the bot is running, it is stopped during extraction and restarted afterwards.
func (a *App) ImportBotBundle(botID string, r io.Reader) error {
	if _, err := a.lookupBotConfig(botID); err != nil {
		return err
	}
	wasRunning := a.mgr.IsRunning(botID)
	if wasRunning {
		if err := a.mgr.Stop(botID); err != nil {
			return err
		}
	}
	importErr := bots.ImportBundleFromReader(r, a.cfg.BotDir(botID))
	if wasRunning {
		if restartErr := a.StartBot(botID); restartErr != nil && importErr == nil {
			importErr = restartErr
		}
	}
	return importErr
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
	a, err := New(opts)
	if err != nil {
		return err
	}
	defer func() { _ = a.Stop() }()
	if err := a.Start(ctx); err != nil {
		return err
	}
	if opts.OnReady != nil {
		opts.OnReady(a.ListIDs())
	}
	<-ctx.Done()
	return a.Stop()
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

// SecretSet stores a credential in secret.db for (botID, scope).
func SecretSet(homeOverride, configOverride, botID, scope, value string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	s, err := OpenSecretStore(homeDir)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	return s.Set(botID, scope, value)
}

// SecretList lists credential scope names stored for botID.
func SecretList(homeOverride, configOverride, botID string) ([]string, error) {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return nil, err
	}
	s, err := OpenSecretStore(homeDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	return s.ListNames(botID), nil
}

// SecretDelete removes a credential from secret.db.
func SecretDelete(homeOverride, configOverride, botID, scope string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	s, err := OpenSecretStore(homeDir)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	return s.Delete(botID, scope)
}

// ExportBundle exports a bot's light state bundle to outPath.
func ExportBundle(homeOverride, configOverride, botID, outPath string) error {
	cfg, err := config.Load(homeOverride, configOverride)
	if err != nil {
		return err
	}
	return bots.ExportBundle(cfg.BotDir(botID), outPath)
}

// ImportBundle imports a bot's light state bundle from inPath.
func ImportBundle(homeOverride, configOverride, botID, inPath string) error {
	homeDir, _, err := config.ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return err
	}
	target := (&config.Config{HomeDir: homeDir}).BotDir(botID)
	return bots.ImportBundle(inPath, target)
}
