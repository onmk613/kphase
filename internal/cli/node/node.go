package node

import (
	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
)

// New 组装 `kphase node` 命令组：本机节点的幂等修复。
func New(opts *options.GlobalOptions) *cobra.Command {
	return utils.Group("node", "Repair this node", "kphase node repair",
		newNodeRepairCmd(opts))
}
