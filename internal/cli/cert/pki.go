package cert

import (
	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
)

// newPkiCmd 返回 `kphase cert pki` 子命令组。
func newPkiCmd(opts *options.GlobalOptions) *cobra.Command {
	return utils.Group("pki",
		"离线 PKI：用已有 CA 签发叶子证书，或只读查看证书内容",
		"kphase cert pki issue",
		newIssueCmd(opts),
		newShowCmd(opts),
	)
}
