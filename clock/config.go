package clock

import (
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/contract"
)

// Config holds pure Go configuration for the official starter clock MCP module.
type Config struct {
	Path         string
	TickInterval time.Duration
}

// Validate checks required fields and applies safe defaults.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("%w: clock path is required", contract.ErrInvalidConfig)
	}
	if c.TickInterval <= 0 {
		c.TickInterval = 500 * time.Millisecond
	}
	return nil
}
