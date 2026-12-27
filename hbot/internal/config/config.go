package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	yamlv3 "gopkg.in/yaml.v3"
)

const (
	DefaultConfigFileName = "config.yaml"
	EnvConfigPath         = "HBOT_CONFIG"
	EnvHomeDir            = "HBOT_HOME"
)

// Config is the root host configuration stored at ~/.hbot/config.yaml.
type Config struct {
	HomeDir string      `koanf:"home_dir" yaml:"home_dir"`
	Bots    []BotConfig `koanf:"bots" yaml:"bots"`
}

// BotConfig defines one managed single-mind bot instance.
type BotConfig struct {
	ID               string           `koanf:"id" yaml:"id"`
	SystemPrompt     string           `koanf:"system_prompt" yaml:"system_prompt,omitempty"`
	MaxSteps         int              `koanf:"max_steps" yaml:"max_steps,omitempty"`
	MaxTokens        int              `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	TimelineLimit    int              `koanf:"timeline_limit" yaml:"timeline_limit,omitempty"`
	CompactThreshold int              `koanf:"compact_threshold" yaml:"compact_threshold,omitempty"`
	PollInterval     string           `koanf:"poll_interval" yaml:"poll_interval,omitempty"`
	DisableSelfMount bool             `koanf:"disable_self_mount" yaml:"disable_self_mount,omitempty"`
	LLM              LLMConfig        `koanf:"llm" yaml:"llm"`
	TriageLLM        *LLMConfig       `koanf:"triage_llm" yaml:"triage_llm,omitempty"`
	Starter          StarterMCPConfig `koanf:"starter" yaml:"starter,omitempty"`
	Hooks            []HookConfig     `koanf:"hooks" yaml:"hooks,omitempty"`
	Telegram         TelegramConfig   `koanf:"telegram" yaml:"telegram,omitempty"`
	Endpoints        []EndpointConfig `koanf:"endpoints" yaml:"endpoints,omitempty"`
}

// StarterMCPConfig toggles the built-in replaceable starter MCP servers (notes, workboard, clock).
// Nil fields default to true.
type StarterMCPConfig struct {
	Notes     *bool `koanf:"notes" yaml:"notes,omitempty"`
	Workboard *bool `koanf:"workboard" yaml:"workboard,omitempty"`
	Clock     *bool `koanf:"clock" yaml:"clock,omitempty"`
}

func boolDefaultTrue(p *bool) bool {
	if p == nil {
		return true
	}
	return *p
}

// NotesEnabled reports whether the embedded notes MCP server should be mounted.
func (s StarterMCPConfig) NotesEnabled() bool { return boolDefaultTrue(s.Notes) }

// WorkboardEnabled reports whether the embedded workboard MCP server should be mounted.
func (s StarterMCPConfig) WorkboardEnabled() bool { return boolDefaultTrue(s.Workboard) }

// ClockEnabled reports whether the embedded clock MCP server should be mounted.
func (s StarterMCPConfig) ClockEnabled() bool { return boolDefaultTrue(s.Clock) }

// HookConfig configures a default lifecycle hook seeded into the bot's state bundle.
type HookConfig struct {
	ID        string         `koanf:"id" yaml:"id"`
	Slot      string         `koanf:"slot" yaml:"slot"`
	Tool      string         `koanf:"tool" yaml:"tool"`
	Args      map[string]any `koanf:"args" yaml:"args,omitempty"`
	Order     int            `koanf:"order" yaml:"order,omitempty"`
	TimeoutMs int            `koanf:"timeout_ms" yaml:"timeout_ms,omitempty"`
	MaxBytes  int            `koanf:"max_bytes" yaml:"max_bytes,omitempty"`
}

// LLMConfig describes the model communication endpoint for a bot.
// Credentials live exclusively in vault/ under VaultScope.
type LLMConfig struct {
	Provider   string `koanf:"provider" yaml:"provider"`
	Model      string `koanf:"model" yaml:"model"`
	BaseURL    string `koanf:"base_url" yaml:"base_url,omitempty"`
	WireMode   string `koanf:"wire_mode" yaml:"wire_mode,omitempty"`
	MaxTokens  int    `koanf:"max_tokens" yaml:"max_tokens,omitempty"`
	VaultScope string `koanf:"vault_scope" yaml:"vault_scope,omitempty"`
}

// TelegramConfig enables the official starter telegram/ embedded MCP server.
// The Bot token lives exclusively in vault/ under VaultScope (default "telegram").
type TelegramConfig struct {
	Enabled        bool    `koanf:"enabled" yaml:"enabled"`
	AllowedChatIDs []int64 `koanf:"allowed_chat_ids" yaml:"allowed_chat_ids,omitempty"`
	APIBaseURL     string  `koanf:"api_base_url" yaml:"api_base_url,omitempty"`
	VaultScope     string  `koanf:"vault_scope" yaml:"vault_scope,omitempty"`
}

// EndpointConfig configures one external standard MCP endpoint.
type EndpointConfig struct {
	ID         string   `koanf:"id" yaml:"id"`
	Kind       string   `koanf:"kind" yaml:"kind"`
	URL        string   `koanf:"url" yaml:"url,omitempty"`
	Command    string   `koanf:"command" yaml:"command,omitempty"`
	Args       []string `koanf:"args" yaml:"args,omitempty"`
	VaultScope string   `koanf:"vault_scope" yaml:"vault_scope,omitempty"`
	AuthHeader string   `koanf:"auth_header" yaml:"auth_header,omitempty"`
}

// DefaultHomeDir resolves the host home directory.
func DefaultHomeDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv(EnvHomeDir)); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: resolve user home: %w", err)
	}
	return filepath.Join(home, ".hbot"), nil
}

// ResolvePaths determines the effective home directory and config file path.
func ResolvePaths(homeOverride, configOverride string) (homeDir, configPath string, err error) {
	homeDir = strings.TrimSpace(homeOverride)
	if homeDir == "" {
		homeDir, err = DefaultHomeDir()
		if err != nil {
			return "", "", err
		}
	}
	configPath = strings.TrimSpace(configOverride)
	if configPath == "" {
		if env := strings.TrimSpace(os.Getenv(EnvConfigPath)); env != "" {
			configPath = env
		} else {
			configPath = filepath.Join(homeDir, DefaultConfigFileName)
		}
	}
	return homeDir, configPath, nil
}

// DefaultConfig returns a starter configuration suitable for single-machine setup.
func DefaultConfig(homeDir string) Config {
	return Config{
		HomeDir: homeDir,
		Bots: []BotConfig{
			{
				ID:               "default",
				SystemPrompt:     "You are a concise, reliable digital teammate. Track ongoing cross-channel work on your workboard, keep long-term rules/notes updated, and confirm delivered events via inbox__mark_read before sleeping.",
				MaxSteps:         12,
				TimelineLimit:    40,
				CompactThreshold: 50,
				PollInterval:     "2s",
				LLM: LLMConfig{
					Provider:   "openai",
					Model:      "gpt-4o-mini",
					WireMode:   "chat_completions",
					VaultScope: "llm",
				},
				Hooks: []HookConfig{
					{
						ID:    "load_agents_md",
						Slot:  "before_system",
						Tool:  "notes__read",
						Args:  map[string]any{"names": []string{"AGENTS.md"}},
						Order: 10,
					},
					{
						ID:    "wake_clock",
						Slot:  "before_wake",
						Tool:  "clock__now",
						Args:  map[string]any{},
						Order: 10,
					},
					{
						ID:    "wake_workboard",
						Slot:  "before_wake",
						Tool:  "workboard__list",
						Args:  map[string]any{"status": "active"},
						Order: 20,
					},
				},
				Telegram: TelegramConfig{
					Enabled:    false,
					VaultScope: "telegram",
				},
			},
		},
	}
}

// SaveDefault initializes homeDir (0700) and writes config.yaml (0600) if missing (or when force is true).
func SaveDefault(homeDir, configPath string, force bool) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return fmt.Errorf("config: create home dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(homeDir, "bots"), 0o700); err != nil {
		return fmt.Errorf("config: create bots dir: %w", err)
	}
	if !force {
		if _, err := os.Stat(configPath); err == nil {
			return fmt.Errorf("config: %s already exists (use --force to overwrite)", configPath)
		}
	}
	cfg := DefaultConfig(homeDir)
	raw, err := yamlv3.Marshal(&cfg)
	if err != nil {
		return fmt.Errorf("config: marshal default: %w", err)
	}
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		return fmt.Errorf("config: write %s: %w", configPath, err)
	}
	return nil
}

// Load reads configPath using koanf/v2 and validates the resulting Config.
func Load(homeOverride, configOverride string) (*Config, error) {
	homeDir, configPath, err := ResolvePaths(homeOverride, configOverride)
	if err != nil {
		return nil, err
	}
	k := koanf.New(".")
	if err := k.Load(file.Provider(configPath), yaml.Parser()); err != nil {
		return nil, fmt.Errorf("config: load %s: %w", configPath, err)
	}
	var cfg Config
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, fmt.Errorf("config: unmarshal %s: %w", configPath, err)
	}
	if strings.TrimSpace(homeOverride) != "" || strings.TrimSpace(cfg.HomeDir) == "" {
		cfg.HomeDir = homeDir
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func validateLLM(label string, llm *LLMConfig) error {
	switch strings.ToLower(strings.TrimSpace(llm.Provider)) {
	case "openai", "anthropic":
	default:
		return fmt.Errorf("config: %s.provider must be openai or anthropic, got %q", label, llm.Provider)
	}
	if strings.TrimSpace(llm.Model) == "" {
		return fmt.Errorf("config: %s.model is required", label)
	}
	if strings.TrimSpace(llm.VaultScope) == "" {
		llm.VaultScope = "llm"
	}
	return nil
}

func validHookSlot(slot string) bool {
	switch slot {
	case "before_system", "before_wake", "before_sleep":
		return true
	default:
		return false
	}
}

// Validate checks structural invariants and fills safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.HomeDir) == "" {
		return errors.New("config: home_dir is required")
	}
	if len(c.Bots) == 0 {
		return errors.New("config: at least one bot must be configured")
	}
	seen := make(map[string]struct{}, len(c.Bots))
	for i := range c.Bots {
		b := &c.Bots[i]
		b.ID = strings.TrimSpace(b.ID)
		if b.ID == "" {
			return fmt.Errorf("config: bots[%d].id is required", i)
		}
		if strings.ContainsAny(b.ID, `/\`) || strings.Contains(b.ID, "..") {
			return fmt.Errorf("config: invalid bot id %q", b.ID)
		}
		if _, dup := seen[b.ID]; dup {
			return fmt.Errorf("config: duplicate bot id %q", b.ID)
		}
		seen[b.ID] = struct{}{}

		if b.MaxSteps <= 0 {
			b.MaxSteps = 12
		}
		if b.PollInterval != "" {
			if _, err := time.ParseDuration(b.PollInterval); err != nil {
				return fmt.Errorf("config: bots[%s].poll_interval: %w", b.ID, err)
			}
		}
		if err := validateLLM(fmt.Sprintf("bots[%s].llm", b.ID), &b.LLM); err != nil {
			return err
		}
		if b.TriageLLM != nil {
			if err := validateLLM(fmt.Sprintf("bots[%s].triage_llm", b.ID), b.TriageLLM); err != nil {
				return err
			}
		}
		for j := range b.Hooks {
			h := &b.Hooks[j]
			h.ID = strings.TrimSpace(h.ID)
			if h.ID == "" {
				return fmt.Errorf("config: bots[%s].hooks[%d].id is required", b.ID, j)
			}
			if !validHookSlot(h.Slot) {
				return fmt.Errorf("config: bots[%s].hooks[%s].slot invalid: %q", b.ID, h.ID, h.Slot)
			}
			if strings.TrimSpace(h.Tool) == "" {
				return fmt.Errorf("config: bots[%s].hooks[%s].tool is required", b.ID, h.ID)
			}
		}
		if strings.TrimSpace(b.Telegram.VaultScope) == "" {
			b.Telegram.VaultScope = "telegram"
		}
		for j := range b.Endpoints {
			ep := &b.Endpoints[j]
			ep.ID = strings.TrimSpace(ep.ID)
			if ep.ID == "" {
				return fmt.Errorf("config: bots[%s].endpoints[%d].id is required", b.ID, j)
			}
			switch ep.Kind {
			case "http":
				if strings.TrimSpace(ep.URL) == "" {
					return fmt.Errorf("config: bots[%s].endpoints[%s].url is required", b.ID, ep.ID)
				}
			case "stdio":
				if strings.TrimSpace(ep.Command) == "" {
					return fmt.Errorf("config: bots[%s].endpoints[%s].command is required", b.ID, ep.ID)
				}
			default:
				return fmt.Errorf("config: bots[%s].endpoints[%s].kind must be http or stdio", b.ID, ep.ID)
			}
		}
	}
	return nil
}

// BotDir returns the light state bundle directory for botID.
func (c *Config) BotDir(botID string) string {
	return filepath.Join(c.HomeDir, "bots", botID)
}
