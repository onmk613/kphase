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

const verifyLong = `只读校验一份 etcd 快照：etcdutl snapshot status（bolt 完整性 + crc32）、
可选的 etcdutl snapshot verify（该版本 etcdutl 支持时），以及与旁边 <file>.meta.json 的一致性
（sha256/size/hash/revision）。任何一项不过都返回非零。

不需要 root，也不需要本机是 master；--output json 原样透出 etcdutl 的字段
（hash/revision/totalKey/totalSize/version）并附上 kphase 的摘要。`

func newVerifyCmd(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify <file>",
		Short: "校验快照完整性（只读）",
		Long:  verifyLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			utl := etcdbackup.EtcdUtl{Runner: deps.Runner()}
			path, err := deps.UtlPath(opts.Paths().LocalBin())
			if err != nil {
				return err
			}
			utl.Path = path
			res, err := etcdbackup.Verify(cmd.Context(), &etcdbackup.VerifyOptions{
				File:   args[0],
				Utl:    utl,
				BinDir: opts.Paths().LocalBin(),
				Store:  deps.Store(),
				Report: opts.Reporter,
			})
			if res != nil {
				if perr := printVerify(cmd, opts, res); perr != nil {
					return perr
				}
			}
			if err != nil {
				return err
			}
			if !res.IntegrityChecked {
				opts.ReporterOrDiscard().Warnf("当前 etcdutl 不支持 snapshot verify，只做了 snapshot status 校验")
			}
			return nil
		},
	}
	return options.Add(cmd, opts, options.OutputFlag|options.DataDirFlag)
}

// printVerify 按 --output 渲染校验结果。
func printVerify(cmd *cobra.Command, opts *options.GlobalOptions, res *etcdbackup.VerifyResult) error {
	return utils.Print(cmd.OutOrStdout(), opts.Output, res, func(w io.Writer) error {
		integrity := "不支持（只做 status）"
		if res.IntegrityChecked {
			integrity = term.YesNo(res.IntegrityOK)
		}
		meta := "（无）"
		if res.Meta != nil {
			meta = fmt.Sprintf("clusterID=%s node=%s takenAt=%s", res.Meta.ClusterID, res.Meta.NodeName,
				res.Meta.TakenAt.UTC().Format("2006-01-02 15:04:05 UTC"))
		}
		_, _ = fmt.Fprint(w, term.KeyValuesOrdered([]term.KeyValue{
			{Key: "file", Value: res.File},
			{Key: "hash", Value: res.HashHex()},
			{Key: "revision", Value: fmt.Sprintf("%d", res.Revision)},
			{Key: "totalKey", Value: fmt.Sprintf("%d", res.TotalKey)},
			{Key: "totalSize", Value: fmt.Sprintf("%d B", res.TotalSize)},
			{Key: "version", Value: res.Version},
			{Key: "size", Value: fmt.Sprintf("%d B", res.Size)},
			{Key: "sha256", Value: res.SHA256},
			{Key: "snapshotVerify", Value: integrity},
			{Key: "meta", Value: meta},
			{Key: "metaMatch", Value: term.YesNo(res.MetaMatch)},
		}))
		if len(res.Warnings) > 0 {
			_, _ = fmt.Fprintf(w, "  说明：%s\n", strings.Join(res.Warnings, "；"))
		}
		return nil
	})
}
