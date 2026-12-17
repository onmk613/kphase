package token

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

// revokeLong 是 `kphase token revoke` 的帮助说明。
const revokeLong = `撤销一个 bootstrap token：删除 kube-system/bootstrap-token-<id> Secret，
并清理 kube-public/cluster-info 里属于它的按 token 键。

<token-id> 是令牌 "<id>.<secret>" 的 6 位 id（如 abcdef），也可以直接传完整令牌。
需要 master 上的 admin kubeconfig（或 --kubeconfig）。令牌不存在时返回非零退出码。`

func newRevoke(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "revoke <token-id>",
		Short: "撤销一个 bootstrap token",
		Long:  revokeLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.DryRun {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "将撤销 bootstrap token %s：删除 kube-system/bootstrap-token-<id> 并清理 cluster-info 里的签名（dry-run 未执行）\n", args[0])
				return nil
			}
			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token revoke 只用于已初始化的集群（需要 master 上的 admin kubeconfig）: %w", err)
			}
			if err := jointoken.Revoke(cmd.Context(), client, args[0]); err != nil {
				if errors.Is(err, jointoken.ErrTokenNotFound) {
					return fmt.Errorf("%w；请核对 token id（kphase token create 输出的 join 命令里 --token 的前 6 位）", err)
				}
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "已撤销 bootstrap token %s\n", args[0])
			return nil
		},
	}
	return options.Add(cmd, opts, options.KubeconfigFlag|options.DryRunFlag|options.DataDirFlag)
}
