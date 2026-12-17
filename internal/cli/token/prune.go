package token

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

const pruneLong = `清理 kube-public/cluster-info 中已过期或对应 bootstrap token 已不存在的按 token 条目。

只清理 cluster-info 里的 jws-kubeconfig-*、jws-cluster-id-*；静态 kubeconfig、
kphase-cluster-id 与配置摘要字段保持不变。
未被清理的 token 仍是有效凭证；过期 bootstrap token Secret 由 KCM 的 token-cleaner
清理（或 kphase token revoke）。`

func newPrune(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "清理过期/失效 token 留下的 cluster-info 条目",
		Long:  pruneLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token prune 只用于已初始化的集群（需要 master 上的 admin kubeconfig）: %w", err)
			}
			res, err := jointoken.PruneExpired(cmd.Context(), client, time.Now(), opts.DryRun)
			if err != nil {
				return err
			}
			if len(res.TokenIDs) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "没有需要清理的过期/失效 token 条目")
				return nil
			}
			verb := "已清理"
			if opts.DryRun {
				verb = "将清理"
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s %d 个过期/失效 token 的 cluster-info 条目（%d 个键）：%s\n",
				verb, len(res.TokenIDs), res.Keys, strings.Join(res.TokenIDs, ", "))
			return nil
		},
	}
	return options.Add(cmd, opts, options.KubeconfigFlag|options.DryRunFlag|options.DataDirFlag)
}
