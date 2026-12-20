package configcmd

import (
	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
)

// New 组装 `kphase config` 命令组。
func New(opts *options.GlobalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Generate and validate the cluster configuration",
	}
	cmd.AddCommand(
		newConfigDefaultCmd(),
		newConfigValidateCmd(opts),
	)
	return cmd
}
