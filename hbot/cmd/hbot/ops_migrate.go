package main

import "github.com/spf13/cobra"

// newOpsMigrateCmd 组装 `ops migrate` 轻状态包迁移子命令组。
func newOpsMigrateCmd(requireRemote opsClientFactory) *cobra.Command {
	migrateCmd := &cobra.Command{Use: "migrate", Short: "Export or import bot light state bundles"}
	migrateCmd.AddCommand(
		newOpsMigrateExportCmd(requireRemote),
		newOpsMigrateImportCmd(requireRemote),
	)
	return migrateCmd
}

// newOpsMigrateExportCmd 创建 `ops migrate export` 子命令，导出指定 Bot 的轻状态包。
func newOpsMigrateExportCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "export <bot_id> <out.tar.gz>",
		Short: "Export a bot light state bundle",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			return cli.ExportBundle(c.Context(), args[0], args[1])
		},
	}
}

// newOpsMigrateImportCmd 创建 `ops migrate import` 子命令，导入指定 Bot 的轻状态包。
func newOpsMigrateImportCmd(requireRemote opsClientFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "import <bot_id> <in.tar.gz>",
		Short: "Import a bot light state bundle",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			cli, err := requireRemote()
			if err != nil {
				return err
			}
			return cli.ImportBundle(c.Context(), args[0], args[1])
		},
	}
}
