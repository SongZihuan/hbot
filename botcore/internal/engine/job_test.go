package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	llmcontract "github.com/SongZihuan/hbot/botcore/common/llm"
)

func TestTimeoutPolicyValidationAndRegistrationErrors(t *testing.T) {
	cases := []struct {
		name   string
		policy llmcontract.ToolTimeoutPolicy
	}{
		{"both zero", llmcontract.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: 0, DefaultBackground: 0, MaxBackground: 0}},
		{"fg negative one", llmcontract.ToolTimeoutPolicy{DefaultForeground: -1, MaxForeground: time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"max fg negative", llmcontract.ToolTimeoutPolicy{DefaultForeground: 0, MaxForeground: -time.Second, DefaultBackground: time.Second, MaxBackground: time.Minute}},
		{"bg negative two", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: -2, MaxBackground: -1}},
		{"max bg negative two", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Minute, DefaultBackground: time.Second, MaxBackground: -2}},
		{"fg exceeds max", llmcontract.ToolTimeoutPolicy{DefaultForeground: 2 * time.Second, MaxForeground: time.Second, DefaultBackground: 0, MaxBackground: 0}},
		{"bg exceeds max", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: 2 * time.Second, MaxBackground: time.Second}},
		{"bg unlimited exceeds finite max", llmcontract.ToolTimeoutPolicy{DefaultForeground: time.Second, MaxForeground: time.Second, DefaultBackground: llmcontract.BackgroundTimeoutUnlimited, MaxBackground: time.Minute}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newMemStore()
			p := tc.policy
			_, err := New(Deps{
				Config:   Config{BotID: "b-invalid"},
				Timeline: st,
				Todo:     st,
				Model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
				Toolsets: map[string]Toolset{"bad": funcToolset{
					specs: []llmcontract.ToolSpec{{Name: "bad__op", Timeout: &p}},
					fn:    func(_ context.Context, c llmcontract.ToolCall) (llmcontract.ToolResult, error) { return llmcontract.ToolResult{ToolCallID: c.ID}, nil },
				}},
			})
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("expected ErrInvalidConfig for %s, got %v", tc.name, err)
			}
		})
	}

	// MaxBackgroundJobs < 0 也在 New 时拒绝。
	st := newMemStore()
	if _, err := New(Deps{
		Config:   Config{BotID: "b-neg-max", MaxBackgroundJobs: -1},
		Timeline: st,
		Todo:     st,
		Model:    funcModel{fn: func(_ context.Context, _ llmcontract.ThinkRequest) (*llmcontract.ThinkResponse, error) { return &llmcontract.ThinkResponse{}, nil }},
	}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for negative MaxBackgroundJobs, got %v", err)
	}
}
