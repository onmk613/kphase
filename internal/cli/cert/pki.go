package cert

import (
	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
)

// newPkiCmd 返回 `kphase cert pki` 子命令组。
func newPkiCmd(opts *options.GlobalOptions) *cobra.Command {
	return utils.Group("pki",
		"Offline PKI: issue leaf certificates from an existing CA or view certificates read-only",
		"kphase cert pki issue",
		newIssueCmd(opts),
		newShowCmd(opts),
	)
}
