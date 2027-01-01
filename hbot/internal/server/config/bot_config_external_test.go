package config_test

import (
	"testing"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

func TestParseBotYAMLRequiresNumericFields(t *testing.T) {
	valid := `id: demo
max_tokens: 4096
llm:
  provider: openai
  model: gpt-4o-mini
  max_tokens: 2048
`
	bc, err := config.ParseBotYAML([]byte(valid), "demo")
	if err != nil {
		t.Fatalf("numeric max_tokens should parse: %v", err)
	}
	if bc.MaxTokens != 4096 || bc.LLM.MaxTokens != 2048 {
		t.Fatalf("unexpected max_tokens: bot=%d llm=%d", bc.MaxTokens, bc.LLM.MaxTokens)
	}

	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "quoted top-level max_tokens",
			raw: `id: demo
max_tokens: "4096"
llm:
  provider: openai
  model: gpt-4o-mini
`,
		},
		{
			name: "quoted llm max_tokens",
			raw: `id: demo
llm:
  provider: openai
  model: gpt-4o-mini
  max_tokens: "2048"
`,
		},
		{
			name: "quoted timeline_limit",
			raw: `id: demo
timeline_limit: "40"
llm:
  provider: openai
  model: gpt-4o-mini
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.ParseBotYAML([]byte(tc.raw), "demo"); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestParseBotYAMLRejectsMaxSteps(t *testing.T) {
	raw := `id: demo
max_steps: 32
llm:
  provider: openai
  model: gpt-4o-mini
`
	if _, err := config.ParseBotYAML([]byte(raw), "demo"); err == nil {
		t.Fatal("expected max_steps to be rejected as unknown field")
	}
}
