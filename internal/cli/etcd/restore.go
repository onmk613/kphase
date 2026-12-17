package etcd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/etcdbackup"
)

const restoreLong = `用快照恢复本机堆叠 etcd 的数据目录。默认要求确认，-y/--assume-yes 跳过。

前置：本机是堆叠 etcd 的 master；快照通过 kphase etcd snapshot verify；
快照 .meta.json 的 clusterID 等于本机 node.yaml 的 clusterID；单成员集群。
多成员集群必须加 --force，并且先停止全部 master 的 kube-apiserver、确认没有写入后
加 --cluster-quiesced：kphase 只能停本机 apiserver，无法替你阻止其它成员继续接收写入。
每个成员必须用同一份快照依次恢复。

步骤：停 kube-apiserver → 停 etcd → 把数据目录改名为 <dataDir>.pre-restore-<ts>（保留供回退）
→ etcdutl snapshot restore → 启动 etcd 等 /health → 单成员启动 kube-apiserver 等 /readyz。
etcd 健康之前的任何失败都会自动回滚到旧数据目录；单成员会重新启动 apiserver，多成员保持
apiserver 停止，直到所有成员恢复完成后人工启动。

快照之后创建的 Secret/对象会丢失；encryption config 必须与快照时一致，否则 Secret 无法解密。`

func newRestoreCmd(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	var force, clusterQuiesced bool
	cmd := &cobra.Command{
		Use:   "restore <file>",
		Short: "用快照恢复本机堆叠 etcd",
		Long:  restoreLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cluster, err := opts.LoadCluster()
			if err != nil {
				return err
			}
			local, err := etcdbackup.ResolveLocal(cluster, opts.Paths())
			if err != nil {
				return err
			}
			utl := etcdbackup.EtcdUtl{Runner: deps.Runner()}
			if utl.Path, err = deps.UtlPath(opts.Paths().LocalBin()); err != nil {
				return err
			}
			ro := &etcdbackup.RestoreOptions{
				File:            args[0],
				Local:           local,
				Force:           force,
				ClusterQuiesced: clusterQuiesced,
				DryRun:          opts.DryRun,
				APIServerPort:   cluster.APIServerPort(),
				Utl:             utl,
				BinDir:          opts.Paths().LocalBin(),
				Store:           deps.Store(),
				FS:              deps.FS(),
				Services:        deps.Services(),
				Health:          deps.Health(),
				Report:          opts.Reporter,
			}
			// 提示写 stderr：--output json 的 stdout 不能被 [y/N] 污染。
			members := ""
			if local.MemberCount > 1 {
				members = fmt.Sprintf("；本集群有 %d 个 etcd 成员，必须先停止所有 master 的 kube-apiserver 并加 --cluster-quiesced", local.MemberCount)
			}
			prompt := fmt.Sprintf("确定用快照 %s 恢复本机 etcd 数据目录 %s 吗？当前数据将改名为 %s.pre-restore-<时间戳> 保留，快照之后创建的对象将丢失%s",
				args[0], local.DataDir, local.DataDir, members)
			if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
				opts.AssumeYes, opts.DryRun, prompt); err != nil {
				return err
			}
			lk, err := opts.LockForWrite()
			if err != nil {
				return err
			}
			defer func() { _ = lk.Close() }()
			res, err := etcdbackup.Restore(cmd.Context(), ro)
			if res != nil {
				if perr := printRestore(cmd, opts, res); perr != nil {
					return perr
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "跳过 clusterID 校验，并允许在多成员集群上恢复（见帮助中的多成员说明）")
	cmd.Flags().BoolVar(&clusterQuiesced, "cluster-quiesced", false, "已停止所有 master 的 kube-apiserver，确认恢复期间没有任何写入")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.OutputFlag|options.DryRunFlag|options.DataDirFlag|options.AssumeYesFlag))
}

// printRestore 按 --output 渲染恢复结果。
func printRestore(cmd *cobra.Command, opts *options.GlobalOptions, res *etcdbackup.RestoreResult) error {
	return utils.Print(cmd.OutOrStdout(), opts.Output, res, func(w io.Writer) error {
		if res.DryRun {
			return printPlan(w, res.Plan)
		}
		rows := []term.KeyValue{
			{Key: "file", Value: res.File},
			{Key: "node", Value: res.NodeName},
			{Key: "dataDir", Value: res.DataDir},
		}
		if res.PreviousDataDir != "" {
			rows = append(rows, term.KeyValue{Key: "previousDataDir", Value: res.PreviousDataDir + "（恢复前数据，供回退）"})
		}
		if res.FailedDataDir != "" {
			rows = append(rows, term.KeyValue{Key: "failedDataDir", Value: res.FailedDataDir})
		}
		rows = append(rows,
			term.KeyValue{Key: "revision", Value: fmt.Sprintf("%d", res.Revision)},
			term.KeyValue{Key: "restored", Value: term.YesNo(res.Restored)},
			term.KeyValue{Key: "rolledBack", Value: term.YesNo(res.RolledBack)},
		)
		_, _ = fmt.Fprint(w, term.KeyValuesOrdered(rows))
		for _, n := range res.Notes {
			_, _ = fmt.Fprintf(w, "  说明：%s\n", n)
		}
		if len(res.Warnings) > 0 {
			_, _ = fmt.Fprintf(w, "  警告：%s\n", strings.Join(res.Warnings, "；"))
		}
		if res.Restored {
			_, _ = fmt.Fprint(w, "  警告：快照之后创建的 Secret/对象已丢失；encryption config 必须与快照时一致，否则 Secret 无法解密\n")
		}
		return nil
	})
}
