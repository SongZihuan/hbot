package main

import (
	"fmt"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
	"github.com/spf13/cobra"
)

// serverInitFlags 保存 `server init` 子命令的标志。
type serverInitFlags struct {
	// force 决定在目标 `config.yaml` 已存在时是否允许覆盖。
	force bool
}

// newServerInitCmd 创建 `hbot server init` 子命令，用于初始化宿主目录与默认配置。
func newServerInitCmd(flags *serverFlags) *cobra.Command {
	var initFlags serverInitFlags
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize server home directory and default config.yaml",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			mode := config.SaveCreateOnly
			if initFlags.force {
				mode = config.SaveOverwrite
			}
			path, err := config.Init(flags.homeDir, flags.configPath, mode)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "initialized %s\n", path)
			return err
		},
	}
	cmd.Flags().BoolVar(&initFlags.force, "force", false, "Overwrite existing config.yaml")
	return cmd
}
