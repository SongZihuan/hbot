package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// newOpsBotCmd 组装 `ops bot` 远程子命令组。
func newOpsBotCmd(requireRemote opsClientFactory) *cobra.Command {
	botCmd := &cobra.Command{Use: "bot", Short: "管理已配置的 Bot"}
	botCmd.AddCommand(
		newOpsBotListCmd(requireRemote),
		newOpsBotStartCmd(requireRemote),
		newOpsBotStopCmd(requireRemote),
		newOpsBotRestartCmd(requireRemote),
		newOpsBotCheckCmd(requireRemote),
		newOpsBotPushCmd(requireRemote),
		newOpsBotGetCmd(requireRemote),
		newOpsBotDeleteCmd(requireRemote),
	)
	return botCmd
}

// newOpsBotListCmd 创建 `ops bot list` 子命令，列出远端 Bot 及其运行状态。
func newOpsBotListCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出远程服务端已配置的 Bot 及其运行状态",
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			list, err := cli.ListBots(c.Context())
			if err != nil {
				return err
			}
			for _, b := range list {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s/%s\n", b.ID, b.State, b.Provider, b.Model)
			}
			return nil
		},
	}
}

// newOpsBotStartCmd 创建 `ops bot start` 子命令，启动单个远端 Bot。
func newOpsBotStartCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "start <bot_id>",
		Short: "在远程服务端启动单个 Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.StartBot(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "started bot %s\n", args[0])
			return err
		},
	}
}

// newOpsBotStopCmd 创建 `ops bot stop` 子命令，停止单个远端 Bot。
func newOpsBotStopCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "stop <bot_id>",
		Short: "在远程服务端停止单个 Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.StopBot(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "stopped bot %s\n", args[0])
			return err
		},
	}
}

// newOpsBotRestartCmd 创建 `ops bot restart` 子命令，重启单个远端 Bot 并重载密钥。
func newOpsBotRestartCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "restart <bot_id>",
		Short: "在远程服务端重启单个 Bot（会重新加载密钥）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.RestartBot(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "restarted bot %s\n", args[0])
			return err
		},
	}
}

// newOpsBotCheckCmd 创建 `ops bot check` 子命令，把 Bot 定义发到服务端远程校验而不写入数据库。
func newOpsBotCheckCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "check <bot_id> [file|-]",
		Short: "远程校验 Bot 定义（不写入数据库，也不启停 Bot）",
		Long:  "将文件或标准输入中的 Bot 定义 YAML 发送到服务端进行远程校验。校验规则与 bot push 完全一致（包括字段格式、Bot ID、${secret.名称} 允许位置及引用密钥是否存在），只校验不写入数据库，也不启动或重启 Bot。",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			raw, err := readBotDefInput(c, args)
			if err != nil {
				return err
			}
			resp, err := cli.CheckBot(c.Context(), args[0], raw)
			if err != nil {
				return err
			}
			if !resp.Valid {
				return fmt.Errorf("bot %s check failed: %s", args[0], resp.Error)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "checked bot %s: ok\n", args[0])
			return err
		},
	}
}

// newOpsBotPushCmd 创建 `ops bot push` 子命令，校验并推送 Bot 定义。
func newOpsBotPushCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "push <bot_id> [file|-]",
		Short: "校验并保存 Bot 定义到 state.db（若正在运行则重启）",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			raw, err := readBotDefInput(c, args)
			if err != nil {
				return err
			}
			if err := cli.PushBot(c.Context(), args[0], raw); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "pushed bot %s\n", args[0])
			return err
		},
	}
}

// newOpsBotGetCmd 创建 `ops bot get` 子命令，打印不含密钥值的当前 Bot 定义。
func newOpsBotGetCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bot_id>",
		Short: "打印当前 Bot 定义（不含密钥值）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			raw, err := cli.GetBot(c.Context(), args[0])
			if err != nil {
				return err
			}
			_, err = c.OutOrStdout().Write(raw)
			return err
		},
	}
}

// newOpsBotDeleteCmd 创建 `ops bot delete` 子命令，停止 Bot 并删除定义文件。
func newOpsBotDeleteCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bot_id>",
		Short: "停止 Bot 并删除其定义（保留运行时状态）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.DeleteBot(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "deleted bot %s\n", args[0])
			return err
		},
	}
}

// readBotDefInput 从文件或标准输入读取待 check 或 push 的 Bot 定义。
func readBotDefInput(c *cobra.Command, args []string) ([]byte, error) {
	if len(args) == 1 || args[1] == "-" {
		return io.ReadAll(c.InOrStdin())
	}
	return os.ReadFile(args[1])
}
