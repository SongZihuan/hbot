package main

import (
	"fmt"

	clientcfg "github.com/SongZihuan/hbot/hbot/internal/client/config"
	clientops "github.com/SongZihuan/hbot/hbot/internal/client/ops"
	"github.com/spf13/cobra"
)

// opsFlags 保存 `ops` 命令树的持久标志。
type opsFlags struct {
	// opsURL 是命令行显式指定的远程 Ops 服务地址。
	opsURL string
	// opsToken 是命令行显式指定的远程 Ops 管理员令牌。
	opsToken string
	// clientConfig 是客户端配置文件路径覆写（默认 `~/.hbot/client.yaml`）。
	clientConfig string
}

// opsClientFactory 惰性解析远程连接配置并构造 [clientops.Client]。
type opsClientFactory func() (*clientops.Client, error)

// newOpsCmd 组装 `hbot ops` 及其远程运维子命令。
func newOpsCmd() *cobra.Command {
	flags := &opsFlags{}
	requireRemote := func() (*clientops.Client, error) {
		resolved, err := clientcfg.ResolveOps(flags.clientConfig, flags.opsURL, flags.opsToken)
		if err != nil {
			return nil, err
		}
		if resolved.URL == "" {
			return nil, fmt.Errorf("remote ops URL not configured (run `hbot ops pair` or pass --url)")
		}
		return clientops.New(resolved.URL, resolved.Token, 0)
	}

	cmd := &cobra.Command{
		Use:   "ops",
		Short: "Remote HTTP operations and bot state management",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	cmd.PersistentFlags().StringVar(&flags.opsURL, "url", "", "Remote Ops server URL (overrides HBOT_OPS_URL / client.yaml)")
	cmd.PersistentFlags().StringVar(&flags.opsToken, "token", "", "Remote Ops admin token (overrides HBOT_OPS_TOKEN / client.yaml)")
	cmd.PersistentFlags().StringVar(&flags.clientConfig, "client-config", "", "Path to client.yaml (default ~/.hbot/client.yaml)")

	cmd.AddCommand(
		newOpsPairCmd(flags),
		newOpsStatusCmd(requireRemote),
		newOpsLogsCmd(requireRemote),
		newOpsBotCmd(requireRemote),
		newOpsSecretCmd(requireRemote),
		newOpsMigrateCmd(requireRemote),
		newOpsTokenCmd(requireRemote),
	)
	return cmd
}
