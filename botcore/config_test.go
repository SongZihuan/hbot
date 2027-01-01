package botcore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SongZihuan/hbot/botcore"
	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
	mcpcontract "github.com/SongZihuan/hbot/botcore/common/mcp"
)

func TestInvalidConfigWrappedAsRootSentinel(t *testing.T) {
	t.Run("timeout policy", func(t *testing.T) {
		cfg := botcore.Config{
			BotID:   "bot-timeout",
			DataDir: t.TempDir(),
			DefaultToolTimeout: &botcore.ToolTimeoutPolicy{
				DefaultForeground: 2 * time.Second,
				MaxForeground:     1 * time.Second,
			},
			LLM: botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
		}
		if err := cfg.Validate(); !errors.Is(err, botcore.ErrInvalidConfig) {
			t.Fatalf("Validate: expected botcore.ErrInvalidConfig, got %v", err)
		}
		if _, err := botcore.New(cfg); !errors.Is(err, botcore.ErrInvalidConfig) {
			t.Fatalf("New: expected botcore.ErrInvalidConfig, got %v", err)
		}
	})

	t.Run("llm model", func(t *testing.T) {
		cfg := botcore.Config{
			BotID:   "bot-llm",
			DataDir: t.TempDir(),
			LLM:     botcore.LLMConfig{Provider: "openai", Model: ""},
		}
		_, err := botcore.New(cfg)
		if !errors.Is(err, botcore.ErrInvalidConfig) {
			t.Fatalf("New: expected botcore.ErrInvalidConfig, got %v", err)
		}
		if !errors.Is(err, llmcontract.ErrInvalidConfig) {
			t.Fatalf("New: expected llmcontract.ErrInvalidConfig in error chain, got %v", err)
		}
	})

	t.Run("mcp endpoint", func(t *testing.T) {
		cfg := botcore.Config{
			BotID:   "bot-mcp",
			DataDir: t.TempDir(),
			LLM:     botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
		}
		inst, err := botcore.New(cfg, botcore.WithEndpoint(botcore.EndpointConfig{
			ID:   "bad",
			Kind: botcore.EndpointHTTP,
			URL:  "",
		}))
		if err != nil {
			t.Fatalf("New: unexpected error: %v", err)
		}
		t.Cleanup(func() { _ = inst.Close() })

		err = inst.Start(context.Background())
		if !errors.Is(err, botcore.ErrInvalidConfig) {
			t.Fatalf("Start: expected botcore.ErrInvalidConfig, got %v", err)
		}
		if !errors.Is(err, mcpcontract.ErrInvalidConfig) {
			t.Fatalf("Start: expected mcpcontract.ErrInvalidConfig in error chain, got %v", err)
		}
	})
}

func TestTimeoutPolicyValidationAndRegistrationErrors(t *testing.T) {
	cases := []struct {
		name   string
		policy botcore.ToolTimeoutPolicy
	}{
		{"both zero", botcore.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: 0, DefaultBackground: 0, MaxBackground: 0}},
		{"fg negative one", botcore.ToolTimeoutPolicy{DefaultForeground: -1, MaxForeground: time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"max fg negative", botcore.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: -time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"bg negative two", botcore.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: -2, MaxBackground: -1}},
		{"max bg negative two", botcore.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: time.Second, MaxBackground: -2}},
		{"fg exceeds max", botcore.ToolTimeoutPolicy{DefaultForeground: 2 * time.Second, MaxForeground: time.Second, DefaultBackground: 0, MaxBackground: 0}},
		{"bg exceeds max", botcore.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: 2 * time.Second, MaxBackground: time.Second}},
		{"bg unlimited exceeds finite max", botcore.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: botcore.BackgroundTimeoutUnlimited, MaxBackground: time.Minute}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.policy
			cfg := botcore.Config{
				BotID:              "b-invalid",
				DataDir:            t.TempDir(),
				DefaultToolTimeout: &p,
				LLM:                botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
			}
			if err := cfg.Validate(); !errors.Is(err, botcore.ErrInvalidConfig) {
				t.Fatalf("Validate: expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
			if _, err := botcore.New(cfg); !errors.Is(err, botcore.ErrInvalidConfig) {
				t.Fatalf("New: expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
		})
	}

	// MaxBackgroundJobs < 0 也在 Validate / New 时拒绝。
	negCfg := botcore.Config{
		BotID:             "b-neg-max",
		DataDir:           t.TempDir(),
		MaxBackgroundJobs: -1,
		LLM:               botcore.LLMConfig{Provider: "openai", Model: "gpt-4o-mini"},
	}
	if err := negCfg.Validate(); !errors.Is(err, botcore.ErrInvalidConfig) {
		t.Fatalf("Validate: expected ErrInvalidConfig for negative MaxBackgroundJobs, got %v", err)
	}
	if _, err := botcore.New(negCfg); !errors.Is(err, botcore.ErrInvalidConfig) {
		t.Fatalf("New: expected ErrInvalidConfig for negative MaxBackgroundJobs, got %v", err)
	}
}
