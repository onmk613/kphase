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

const restoreLong = `Restore the local stacked etcd data directory from a snapshot. Confirmation is required by default; -y/--assume-yes skips it.

Prerequisites: this host is a master with stacked etcd; the snapshot passes kphase etcd snapshot verify;
the snapshot's .meta.json clusterID matches this host's node.yaml clusterID; single-member cluster.
For multi-member clusters you must pass --force, first stop kube-apiserver on every master, confirm
there are no writes, then pass --cluster-quiesced: kphase can only stop the local apiserver and
cannot prevent other members from accepting writes. Restore each member with the same snapshot, one at a time.

Steps: stop kube-apiserver -> stop etcd -> rename the data directory to <dataDir>.pre-restore-<ts> (kept for rollback)
-> etcdutl snapshot restore -> start etcd and wait for /health -> on single-member clusters start kube-apiserver and wait for /readyz.
Any failure before etcd is healthy rolls back to the old data directory automatically. On single-member clusters
the apiserver is restarted; on multi-member clusters it stays stopped until all members are restored and started manually.

Secrets/objects created after the snapshot are lost; the encryption config must match the snapshot, otherwise Secrets cannot be decrypted.`

func newRestoreCmd(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	var force, clusterQuiesced bool
	cmd := &cobra.Command{
		Use:   "restore <file>",
		Short: "Restore local stacked etcd from a snapshot",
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
				members = fmt.Sprintf("; this cluster has %d etcd members; stop kube-apiserver on every master and pass --cluster-quiesced first", local.MemberCount)
			}
			prompt := fmt.Sprintf("Restore from snapshot %s into the local etcd data directory %s? The current data will be renamed to %s.pre-restore-<timestamp> and kept for rollback; objects created after the snapshot will be lost%s",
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
	cmd.Flags().BoolVar(&force, "force", false, "skip the clusterID check and allow restoring on multi-member clusters (see the multi-member notes in the help)")
	cmd.Flags().BoolVar(&clusterQuiesced, "cluster-quiesced", false, "kube-apiserver has been stopped on every master and no writes are happening during the restore")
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
			rows = append(rows, term.KeyValue{Key: "previousDataDir", Value: res.PreviousDataDir + " (pre-restore data, kept for rollback)"})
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
			_, _ = fmt.Fprintf(w, "  Note: %s\n", n)
		}
		if len(res.Warnings) > 0 {
			_, _ = fmt.Fprintf(w, "  Warning: %s\n", strings.Join(res.Warnings, "; "))
		}
		if res.Restored {
			_, _ = fmt.Fprint(w, "  Warning: Secrets/objects created after the snapshot are lost; the encryption config must match the snapshot, otherwise Secrets cannot be decrypted\n")
		}
		return nil
	})
}
