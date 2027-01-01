package main

import (
	"encoding/json"

	"github.com/spf13/cobra"
)

// newOpsStatusCmd 创建 `hbot ops status` 子命令，查询远端服务端整体状态。
func newOpsStatusCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "通过 Ops API 查询远程服务端状态",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			st, err := cli.Status(c.Context())
			if err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(st)
		},
	}
}

// newOpsLogsCmd 创建 `hbot ops logs` 子命令，读取远端服务端末尾日志。
func newOpsLogsCmd(requireRemote opsClientFactory) *cobra.Command {
	var logLines int
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "通过 Ops API 查看远程服务端末尾日志",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			return cli.Logs(c.Context(), logLines, c.OutOrStdout())
		},
	}
	cmd.Flags().IntVarP(&logLines, "lines", "n", 50, "显示的末尾日志行数")
	return cmd
}
