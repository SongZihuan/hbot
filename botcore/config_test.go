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
