package main

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

// newOpsTokenCmd 组装 `ops token` 管理员令牌管理子命令组。
func newOpsTokenCmd(requireRemote opsClientFactory) *cobra.Command {
	tokenCmd := &cobra.Command{Use: "token", Short: "管理远程 Ops 管理员令牌"}
	tokenCmd.AddCommand(
		newOpsTokenListCmd(requireRemote),
		newOpsTokenIssueCmd(requireRemote),
		newOpsTokenRevokeCmd(requireRemote),
	)
	return tokenCmd
}

// newOpsTokenListCmd 创建 `ops token list` 子命令，列出全部管理员令牌元数据。
func newOpsTokenListCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "列出 Ops 管理员令牌元数据",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			toks, err := cli.ListTokens(c.Context())
			if err != nil {
				return err
			}
			for _, t := range toks {
				_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\trevoked=%t\t%s\n", t.ID, t.Label, t.Revoked, t.CreatedAt.Format("2006-01-02T15:04:05Z"))
			}
			return nil
		},
	}
}

// newOpsTokenIssueCmd 创建 `ops token issue` 子命令，签发新的管理员令牌。
func newOpsTokenIssueCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "issue [label]",
		Short: "签发新的 Ops 管理员令牌",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			label := ""
			if len(args) > 0 {
				label = args[0]
			}
			issued, err := cli.IssueToken(c.Context(), label)
			if err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(issued)
		},
	}
}

// newOpsTokenRevokeCmd 创建 `ops token revoke` 子命令，按令牌 ID 吊销管理员令牌。
func newOpsTokenRevokeCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <token_id>",
		Short: "按 ID 吊销 Ops 管理员令牌",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			if err := cli.RevokeToken(c.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "revoked token %s\n", args[0])
			return err
		},
	}
}
