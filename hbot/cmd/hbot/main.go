// Package main 提供 hbot 命令行入口。
package main

import (
	"fmt"
	"os"

	"github.com/SongZihuan/hbot/hbot/internal/server/app"
	"github.com/spf13/cobra"
)

// main 启动 CLI，并按 [run] 的退出码结束进程。
func main() {
	os.Exit(run(newRootCmd(), os.Args[1:]))
}

// run 执行 CLI 并返回进程退出码。
//
// 错误只写一次到命令的 stderr，避免 cobra 默认的 Error 行与入口重复打印。
func run(cmd *cobra.Command, args []string) int {
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), err)
		return 1
	}
	return 0
}

// newRootCmd 组装 hbot 根命令及其 server、ops、chat、version 子命令。
func newRootCmd() *cobra.Command {
	var homeDir string
	var configPath string

	root := &cobra.Command{
		Use:   "hbot",
		Short: "Minimal open-source digital employee runtime and control plane",
		// cobra 在参数和 flag 校验之后才跑 PersistentPreRun。这里再关掉用法，
		// 未知 flag、缺参和参数个数错误仍会打印用法，RunE 里的运行时错误则不会。
		// 当前子命令都没有自己的 PersistentPreRun；若以后新增，cobra 默认只执行最近的一个钩子。
		PersistentPreRun: silenceUsageAfterFlagParse,
	}
	root.PersistentFlags().StringVar(&homeDir, "home", "", "HBot home directory (default ~/.hbot)")
	root.PersistentFlags().StringVar(&configPath, "config", "", "Path to config.yaml")

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print hbot version",
		Run: func(_ *cobra.Command, _ []string) {
			fmt.Println("hbot " + app.Version)
		},
	}

	root.AddCommand(newServerCmd(&homeDir, &configPath), newOpsCmd(&homeDir, &configPath), newChatCmd(), versionCmd)
	silenceCommandErrors(root)
	return root
}

// silenceUsageAfterFlagParse 在 flag 与参数校验通过后关闭用法输出。
//
// cobra 把 [cobra.Command.SilenceUsage] 记在当前命令上，因此必须改 cmd 而不是只改根命令。
func silenceUsageAfterFlagParse(cmd *cobra.Command, _ []string) {
	cmd.SilenceUsage = true
}

// silenceCommandErrors 关闭 cobra 自己打印的错误行。
//
// 查找子命令失败时，cobra 检查的是已匹配命令的 [cobra.Command.SilenceErrors]，不会继承根命令，
// 所以需要遍历整棵命令树。错误由 [run] 统一打印。
func silenceCommandErrors(cmd *cobra.Command) {
	cmd.SilenceErrors = true
	for _, child := range cmd.Commands() {
		silenceCommandErrors(child)
	}
}
