package botcore

import (
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

// Config configures a single embedded botcore.Instance.
type Config struct {
	BotID        string
	DataDir      string
	SystemPrompt string
	MaxSteps     int
	MaxTokens    int
	HistoryLimit int
	TurnTimeout  time.Duration
	PollInterval time.Duration
	PollWaitSec  int
	LLM          LLMConfig
}

// Validate checks required fields and applies safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.BotID) == "" {
		return fmt.Errorf("%w: bot ID is required", contract.ErrInvalidConfig)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("%w: data dir is required", contract.ErrInvalidConfig)
	}
	if c.MaxSteps <= 0 {
		c.MaxSteps = 12
	}
	if c.HistoryLimit <= 0 {
		c.HistoryLimit = 30
	}
	if c.TurnTimeout <= 0 {
		c.TurnTimeout = defaultTurnTimeout()
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 2 * time.Second
	}
	if c.PollWaitSec <= 0 {
		c.PollWaitSec = 10
	}
	return nil
}
