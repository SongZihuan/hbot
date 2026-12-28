package workboard

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/contract"
)

// Config holds pure Go configuration for the official starter workboard MCP module.
type Config struct {
	Path string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("%w: workboard path is required", contract.ErrInvalidConfig)
	}
	return nil
}
