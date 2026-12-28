package telegram

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// ErrInvalidConfig indicates a telegram Config failed validation.
var ErrInvalidConfig = errors.New("telegram: invalid config")

// Config holds pure Go configuration for the official starter Telegram MCP module.
type Config struct {
	BotToken        string
	AllowedChatIDs  []int64
	APIBaseURL      string
	HTTPClient      *http.Client
	EventBufferSize int
	PollTimeout     time.Duration
	Logger          *slog.Logger
}

// Validate checks required fields and applies safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.BotToken) == "" {
		return fmt.Errorf("%w: telegram bot token is required", ErrInvalidConfig)
	}
	if c.EventBufferSize <= 0 {
		c.EventBufferSize = 512
	}
	if c.PollTimeout <= 0 {
		c.PollTimeout = 30 * time.Second
	}
	return nil
}
