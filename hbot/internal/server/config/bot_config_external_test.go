package config_test

import (
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestParseBotYAMLRejectsQuotedNumber(t *testing.T) {
	raw := `id: demo
max_tokens: "4096"
llm:
  provider: openai
  model: gpt-4o-mini
`
	if _, err := config.ParseBotYAML([]byte(raw), "demo"); err == nil {
		t.Fatal("expected quoted number to be rejected")
	}
}

func TestParseBotYAMLRejectsUnknownField(t *testing.T) {
	raw := `id: demo
max_steps: 32
llm:
  provider: openai
  model: gpt-4o-mini
`
	if _, err := config.ParseBotYAML([]byte(raw), "demo"); err == nil {
		t.Fatal("expected unknown field to be rejected")
	}
}
