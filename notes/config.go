package notes

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidConfig indicates a notes Config failed validation.
var ErrInvalidConfig = errors.New("notes: invalid config")

// Config holds pure Go configuration for the official starter notes MCP module.
type Config struct {
	Dir string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Dir) == "" {
		return fmt.Errorf("%w: notes dir is required", ErrInvalidConfig)
	}
	return nil
}
