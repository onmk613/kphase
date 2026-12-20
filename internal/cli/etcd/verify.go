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

const verifyLong = `Read-only verification of an etcd snapshot: etcdutl snapshot status (bolt integrity + crc32),
an optional etcdutl snapshot verify (when supported by this etcdutl version), and consistency with
the adjacent <file>.meta.json (sha256/size/hash/revision). A non-zero exit is returned if any check fails.

Root and master are not required. With --output json, the etcdutl fields
(hash/revision/totalKey/totalSize/version) are passed through with a kphase summary added.`

func newVerifyCmd(opts *options.GlobalOptions, deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify <file>",
		Short: "Verify snapshot integrity (read-only)",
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
				opts.ReporterOrDiscard().Warnf("this etcdutl does not support snapshot verify; only snapshot status was checked")
			}
			return nil
		},
	}
	return options.Add(cmd, opts, options.OutputFlag|options.DataDirFlag)
}

// printVerify 按 --output 渲染校验结果。
func printVerify(cmd *cobra.Command, opts *options.GlobalOptions, res *etcdbackup.VerifyResult) error {
	return utils.Print(cmd.OutOrStdout(), opts.Output, res, func(w io.Writer) error {
		integrity := "unsupported (status only)"
		if res.IntegrityChecked {
			integrity = term.YesNo(res.IntegrityOK)
		}
		meta := "(none)"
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
			_, _ = fmt.Fprintf(w, "  Note: %s\n", strings.Join(res.Warnings, "; "))
		}
		return nil
	})
}
