package etcd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/etcdbackup"
)

const createLong = `Create a snapshot on the local stacked etcd member (streamed from 127.0.0.1:2379),
then immediately verify it with etcdutl and write <file>.meta.json next to it
(clusterID, member, revision, hash).

Must be run on a master with stacked etcd; for external etcd, use its own backup mechanism.
An existing snapshot with the same name is never overwritten. The snapshot contains all cluster
data (including Secrets); store it on external storage.`

func newCreateCmd(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <file>",
		Short: "Create a snapshot of the local stacked etcd member",
		Long:  createLong,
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
			// etcdutl 在拉快照之前就要定位：缺工具时不应先写出一份无法校验的大文件。
			utl := etcdbackup.EtcdUtl{Runner: deps.Runner()}
			if utl.Path, err = deps.UtlPath(opts.Paths().LocalBin()); err != nil {
				return err
			}
			co := &etcdbackup.CreateOptions{
				File:      args[0],
				Local:     local,
				Cluster:   cluster,
				NewClient: deps.Client,
				CheckPKI:  deps.CheckPKI,
				Store:     deps.Store(),
				Utl:       utl,
				BinDir:    opts.Paths().LocalBin(),
				DryRun:    opts.DryRun,
				Report:    opts.Reporter,
			}
			if opts.DryRun {
				// dry-run 不加锁、不连接 etcd：只打印计划。
				res, err := etcdbackup.Create(cmd.Context(), co)
				if res != nil {
					if perr := printCreate(cmd, opts, res); perr != nil {
						return perr
					}
				}
				return err
			}
			lk, err := opts.LockForWrite()
			if err != nil {
				return err
			}
			defer func() { _ = lk.Close() }()
			res, err := etcdbackup.Create(cmd.Context(), co)
			if res != nil {
				if perr := printCreate(cmd, opts, res); perr != nil {
					return perr
				}
			}
			return err
		},
	}
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.OutputFlag|options.DryRunFlag|options.DataDirFlag))
}

// printCreate 按 --output 渲染创建结果。
func printCreate(cmd *cobra.Command, opts *options.GlobalOptions, res *etcdbackup.CreateResult) error {
	return utils.Print(cmd.OutOrStdout(), opts.Output, res, func(w io.Writer) error {
		if res.DryRun {
			return printPlan(w, res.Plan)
		}
		state := "yes"
		if !res.Verified {
			state = "no"
		}
		_, _ = fmt.Fprint(w, term.KeyValuesOrdered([]term.KeyValue{
			{Key: "file", Value: res.File},
			{Key: "metaFile", Value: res.MetaFile},
			{Key: "node", Value: res.NodeName},
			{Key: "clusterID", Value: res.ClusterID},
			{Key: "memberID", Value: res.MemberID},
			{Key: "takenAt", Value: res.TakenAt.UTC().Format("2006-01-02 15:04:05 UTC")},
			{Key: "etcdVersion", Value: res.EtcdVersion},
			{Key: "kubernetesVersion", Value: res.KubernetesVersion},
			{Key: "revision", Value: fmt.Sprintf("%d", res.Revision)},
			{Key: "totalKey", Value: fmt.Sprintf("%d", res.TotalKey)},
			{Key: "hash", Value: res.Hash},
			{Key: "size", Value: fmt.Sprintf("%d B", res.Size)},
			{Key: "sha256", Value: res.SHA256},
			{Key: "verified", Value: state},
			{Key: "durationMs", Value: fmt.Sprintf("%d", res.DurationMS)},
		}))
		return nil
	})
}
