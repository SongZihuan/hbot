package botcore

import (
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
)

// Config 配置单个嵌入式单一主体 botcore.Instance。
type Config struct {
	BotID              string
	DataDir            string
	SystemPrompt       string
	MaxSteps           int
	MaxTokens          int
	TimelineLimit      int
	HistoryLimit       int // Deprecated alias for TimelineLimit.
	CompactThreshold   int
	TurnTimeout        time.Duration
	PollInterval       time.Duration
	PollWaitSec        int
	MaxToolOutputBytes int
	MaxInboxAttempts   int
	MaxSleepRejects    int
	InterruptGrace     time.Duration
	PassiveMaxBatch    int
	PassiveMaxWait     time.Duration
	DisableSelfMount   bool
	DefaultHooks       []HookSpec
	DefaultRoutines    []RoutineSpec
	LLM                LLMConfig
	TriageLLM          *LLMConfig
}

// Validate 检查必填字段并填充安全默认值。
func (c *Config) Validate() error {
	if strings.TrimSpace(c.BotID) == "" {
		return fmt.Errorf("%w: bot ID is required", core.ErrInvalidConfig)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("%w: data dir is required", core.ErrInvalidConfig)
	}
	if c.MaxSteps <= 0 {
		c.MaxSteps = 32
	}
	if c.TimelineLimit <= 0 {
		if c.HistoryLimit > 0 {
			c.TimelineLimit = c.HistoryLimit
		} else {
			c.TimelineLimit = 40
		}
	}
	if c.CompactThreshold <= 0 {
		c.CompactThreshold = 50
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
	if c.MaxToolOutputBytes <= 0 {
		c.MaxToolOutputBytes = 16384
	}
	if c.MaxInboxAttempts <= 0 {
		c.MaxInboxAttempts = 3
	}
	if c.MaxSleepRejects <= 0 {
		c.MaxSleepRejects = 2
	}
	if c.InterruptGrace <= 0 {
		c.InterruptGrace = 1500 * time.Millisecond
	}
	if c.PassiveMaxBatch <= 0 {
		c.PassiveMaxBatch = 20
	}
	if c.PassiveMaxWait <= 0 {
		c.PassiveMaxWait = 10 * time.Minute
	}
	return nil
}
