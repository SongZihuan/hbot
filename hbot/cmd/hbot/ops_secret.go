package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// newOpsSecretCmd 组装 `ops secret` 凭据管理子命令组。
func newOpsSecretCmd(requireRemote opsClientFactory) *cobra.Command {
	secretCmd := &cobra.Command{Use: "secret", Short: "管理远程密钥库中的隔离凭据"}
	secretCmd.AddCommand(
		newOpsSecretSetCmd(requireRemote),
		newOpsSecretListCmd(requireRemote),
		newOpsSecretDeleteCmd(requireRemote),
	)
	return secretCmd
}

// newOpsSecretSetCmd 创建 `ops secret set` 子命令，从标准输入读取密钥并经 X25519 信封加密写入远端。
func newOpsSecretSetCmd(requireRemote opsClientFactory) *cobra.Command {
	var secretRestart bool
	cmd := &cobra.Command{
		Use:   "set <bot_id> <scope>",
		Short: "从标准输入读取凭据，经 X25519 信封加密后写入远程密钥库",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			data, err := io.ReadAll(bufio.NewReader(c.InOrStdin()))
			if err != nil {
				return err
			}
			val := strings.TrimSpace(string(data))
			if val == "" {
				return fmt.Errorf("empty secret on stdin")
			}
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.SetSecret(c.Context(), args[0], args[1], val); err != nil {
				return err
			}
			if _, err = fmt.Fprintf(c.OutOrStdout(), "stored remote secret %s/%s\n", args[0], args[1]); err != nil {
				return err
			}
			if !secretRestart {
				return nil
			}
			if err := cli.RestartBot(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "restarted bot %s\n", args[0])
			return err
		},
	}
	cmd.Flags().BoolVar(&secretRestart, "restart", false, "写入密钥后重启该 Bot")
	return cmd
}

// newOpsSecretListCmd 创建 `ops secret list` 子命令，仅列出已存储凭据的 scope 名称。
func newOpsSecretListCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "list <bot_id>",
		Short: "列出已保存的凭据名称（不显示密钥值）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			scopes, err := cli.ListSecrets(c.Context(), args[0])
			if err != nil {
				return err
			}
			for _, s := range scopes {
				_, _ = fmt.Fprintln(c.OutOrStdout(), s)
			}
			return nil
		},
	}
}

// newOpsSecretDeleteCmd 创建 `ops secret delete` 子命令，删除远端指定凭据条目。
func newOpsSecretDeleteCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <bot_id> <scope>",
		Short: "删除已保存的凭据",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			return cli.DeleteSecret(c.Context(), args[0], args[1])
		},
	}
}
