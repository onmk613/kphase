package bundle

import (
	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
)

func New(opts *options.GlobalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "bundle",
		Short: "Manage offline artifact bundles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newPackCmd(opts), newListCmd(opts), newLoadCmd(opts), newVerifyCmd(opts))
	return cmd
}
