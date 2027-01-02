package botruntime

import (
	"context"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// SetBotRunnerForTest 注入自定义 Bot 运行函数，仅供外部测试包验证重启与故障隔离行为。
func SetBotRunnerForTest(r *Runtime, fn func(ctx context.Context, bc config.BotConfig, onReady func()) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serveBot = fn
}
