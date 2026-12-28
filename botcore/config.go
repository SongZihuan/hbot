package botcore

import (
	"fmt"
	"strings"
	"time"

	"github.com/SongZihuan/hbot/botcore/internal/core"
)

// Config 配置单个嵌入式单一主体 [Instance]。
type Config struct {
	// BotID 标识当前 Bot，并作为轻状态包归属；必填。
	BotID string
	// DataDir 是该 Bot 的轻状态包目录；必填。
	DataDir string
	// SystemPrompt 是用户侧系统提示，会拼在内核协议提示之后。
	SystemPrompt string
	// MaxSteps 限制单次唤醒周期的推理步数；<=0 时默认为 32。
	MaxSteps int
	// MaxTokens 限制单次唤醒周期累计 Token；<=0 表示不限制。
	MaxTokens int
	// TimelineLimit 是组装上下文时读取的活跃时间线条数；<=0 时默认为 40。
	TimelineLimit int
	// HistoryLimit 是 [Config.TimelineLimit] 的废弃别名，仅在 TimelineLimit 未设置时生效。
	//
	// Deprecated: 请改用 TimelineLimit。
	HistoryLimit int
	// CompactThreshold 是触发滚动压缩的活跃时间线条数；<=0 时默认为 50。
	CompactThreshold int
	// TurnTimeout 是单次唤醒周期的总超时；<=0 时默认为 5 分钟。
	TurnTimeout time.Duration
	// PollInterval 是 MCP 事件 poll 空结果后的等待间隔；<=0 时默认为 2 秒。
	PollInterval time.Duration
	// PollWaitSec 是单次 events/poll 的长轮询等待秒数；<=0 时默认为 10。
	PollWaitSec int
	// MaxToolOutputBytes 截断单次工具输出；<=0 时默认为 16384。
	MaxToolOutputBytes int
	// MaxInboxAttempts 是未读事件失败重试上限；<=0 时默认为 3。
	MaxInboxAttempts int
	// MaxSleepRejects 是休眠门禁连续驳回上限；<=0 时默认为 2。
	MaxSleepRejects int
	// InterruptGrace 是 interrupt 后留给进行中工具的宽限期；<=0 时默认为 1500ms。
	InterruptGrace time.Duration
	// PassiveMaxBatch 是被动事件积压唤醒阈值；<=0 时默认为 20。
	PassiveMaxBatch int
	// PassiveMaxWait 是被动事件最长等待时间；<=0 时默认为 10 分钟。
	PassiveMaxWait time.Duration
	// DisableSelfMount 为 true 时禁止模型自行挂载 Hook 或定义 Routine。
	DisableSelfMount bool
	// DefaultHooks 是启动时写入的默认 Hook。
	DefaultHooks []HookSpec
	// DefaultRoutines 是启动时写入的默认 Routine。
	DefaultRoutines []RoutineSpec
	// LLM 配置主推理模型。
	LLM LLMConfig
	// TriageLLM 可选，配置分流小模型；为空则使用默认分流。
	TriageLLM *LLMConfig
}

// Validate 检查必填字段并填充安全默认值。
//
// BotID 与 DataDir 为空时返回错误；其余数值字段在 <=0 时写入文档约定的默认值。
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
