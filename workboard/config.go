package workboard

import (
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidConfig indicates a workboard Config failed validation.
var ErrInvalidConfig = errors.New("workboard: invalid config")

// Config holds pure Go configuration for the official starter workboard MCP module.
type Config struct {
	Path string
}

// Validate checks required fields.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("%w: workboard path is required", ErrInvalidConfig)
	}
	return nil
}
