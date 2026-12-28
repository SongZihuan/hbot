package notes

import (
	"fmt"
	"strings"

	"github.com/SongZihuan/hbot/contract"
)

// Config holds pure Go configuration for the official starter notes MCP module.
type Config struct {
	Dir string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Dir) == "" {
		return fmt.Errorf("%w: notes dir is required", contract.ErrInvalidConfig)
	}
	return nil
}
