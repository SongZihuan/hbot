package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// newOpsBotCmd 组装 ops bot 远程子命令。
func newOpsBotCmd(requireRemote opsClientFactory) *cobra.Command {
	botCmd := &cobra.Command{Use: "bot", Short: "Manage configured bots"}
	botCmd.AddCommand(
		newOpsBotListCmd(requireRemote),
		newOpsBotStartCmd(requireRemote),
		newOpsBotStopCmd(requireRemote),
		newOpsBotRestartCmd(requireRemote),
		newOpsBotPushCmd(requireRemote),
		newOpsBotGetCmd(requireRemote),
		newOpsBotDeleteCmd(requireRemote),
	)
	return botCmd
}

func newOpsBotListCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured bots and live status on the remote server",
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

func newOpsBotStartCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "start <bot_id>",
		Short: "Start a single bot on the remote server",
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

func newOpsBotStopCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "stop <bot_id>",
		Short: "Stop a single bot on the remote server",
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

func newOpsBotRestartCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "restart <bot_id>",
		Short: "Restart a single bot on the remote server (reloads secrets)",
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

func newOpsBotPushCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "push <bot_id> [file|-]",
		Short: "Validate and push a bot definition, then restart only that bot",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			raw, err := readBotPushInput(c, args)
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

func newOpsBotGetCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "get <bot_id>",
		Short: "Print the current bot definition without secret values",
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

func newOpsBotDeleteCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bot_id>",
		Short: "Stop a bot and remove its definition; runtime state is kept",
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

// readBotPushInput 从文件或标准输入读取待 push 的 Bot 定义。
func readBotPushInput(c *cobra.Command, args []string) ([]byte, error) {
	if len(args) == 1 || args[1] == "-" {
		return io.ReadAll(c.InOrStdin())
	}
	return os.ReadFile(args[1])
}
