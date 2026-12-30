package bundle

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/material"
)

const loadLong = `Import an artifact bundle from a local .tar.zst archive into the artifact store.

The archive must contain meta.json; it is installed under /usr/local/kphase/artifacts/<material> (the material key:\nv<k8s>-kp.<n> for the official default material, v<k8s>-x-<hash> for a site material built from cluster.yaml overrides).
Import is the only thing this command does: release/arch/images all come from the archive meta; no network, no build, no image selection.
--dry-run only reports where files would be written; nothing is written.
--check only verifies archive integrity (no artifact store writes, no lock), equivalent to the former bundle verify <archive>.

This command only imports artifacts and never rewrites the local cluster.yaml: configuration is written by init/join -f or cluster bootstrap parameters.
An existing local configuration is not overwritten before or after the import.

The archive digest must be verified by default: via --sha256, or by reading the <archive>.sha256 produced by pack alongside the archive.
If neither exists, the import is refused by default - binaries from the bundle go straight into /usr/local/bin, and an unknown archive must not slip through without a digest.
Use --allow-unverified explicitly when you trust the archive (a warning is printed).
The whole import holds the write lock on the data directory and does not write to the artifact store concurrently with init/join/reset.

Archives are produced by kphase bundle pack (or make dist); multiple releases can coexist in the same artifact store.`

// errNoDigest 是"没有可用摘要"的默认拒绝；--allow-unverified 显式放行。
var errNoDigest = errors.New("no digest to verify")

func newLoadCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		sha256          string
		noArch          bool
		overwrite       bool
		allowUnverified bool
		check           bool
	)
	cmd := &cobra.Command{
		Use:   "load <archive>",
		Short: "Import the artifact store from a local archive",
		Long:  loadLong,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLoad(cmd, opts, args[0], loadFlags{
				sha256:          sha256,
				noArch:          noArch,
				overwrite:       overwrite,
				allowUnverified: allowUnverified,
				check:           check,
			})
		},
	}
	cmd.Flags().StringVar(&sha256, "sha256", "", "expected sha256 of the archive (defaults to the adjacent .sha256)")
	cmd.Flags().BoolVar(&noArch, "no-arch", false, "skip the archive target architecture check")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "re-extract the artifact directory for an existing release")
	cmd.Flags().BoolVar(&allowUnverified, "allow-unverified", false, "allow import without a digest (explicit risk; a warning is printed)")
	cmd.Flags().BoolVar(&check, "check", false, "verify the archive only, do not import (read-only; returns non-zero if verification fails)")
	return options.RequireRootExcept(options.Add(cmd, opts,
		options.DryRunFlag|options.OutputFlag|options.DataDirFlag), "check")
}

// loadFlags 是 load 的全部开关。
type loadFlags struct {
	sha256          string
	noArch          bool
	overwrite       bool
	allowUnverified bool
	check           bool
}

func runLoad(cmd *cobra.Command, opts *options.GlobalOptions, archivePath string, flags loadFlags) error {
	if flags.check && flags.overwrite {
		return fmt.Errorf("--check only verifies the archive and cannot be combined with --overwrite")
	}
	meta, err := artifact.ReadMetaFromArchive(archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("artifact: archive %s does not exist; on the build host run `kphase bundle pack` (or make dist), then copy it to this host", archivePath)
		}
		return err
	}
	if !flags.noArch {
		if err := meta.CheckPlatform(runtime.GOOS, runtime.GOARCH); err != nil {
			return err
		}
	}
	expected, err := resolveArchiveDigest(archivePath, flags.sha256, flags.allowUnverified, opts)
	if err != nil {
		return err
	}
	if flags.check {
		if expected != "" {
			if err := checkArchiveDigest(archivePath, expected); err != nil {
				return err
			}
		}
		report, err := artifact.VerifyArchive(cmd.Context(), archivePath, artifact.VerifyOptions{NoArch: flags.noArch})
		if err != nil {
			return err
		}
		if err := printVerifyReport(cmd.OutOrStdout(), opts.Output, report); err != nil {
			return err
		}
		return report.Error()
	}
	warnMaterialMismatch(opts, meta)
	dest, err := materialVariantDir(opts, meta.Material(), meta.OS, meta.Arch, len(meta.Images) > 0)
	if err != nil {
		return err
	}
	if opts.DryRun {
		if expected != "" {
			if err := checkArchiveDigest(archivePath, expected); err != nil {
				return err
			}
		}
		return printLoadResult(cmd, opts, meta, dest, archivePath, true)
	}
	// 整个导入过程持有写锁：解包 + 目录替换期间不能让 init/join/reset 同时
	// 读写同一个物料库。dry-run 不加锁（LockForWrite 返回 nil）。
	lk, err := opts.LockForWrite()
	if err != nil {
		return err
	}
	defer func() { _ = lk.Close() }()
	installed, err := artifact.Install(cmd.Context(), archivePath, dest, artifact.InstallOptions{
		ExpectedSHA256: expected,
		Force:          flags.overwrite,
		Reporter:       opts.ReporterOrDiscard().Infof,
	})
	if err != nil {
		return fmt.Errorf("artifact: failed to import %s: %w", archivePath, err)
	}
	return printLoadResult(cmd, opts, installed, dest, archivePath, false)
}

// resolveArchiveDigest 决定本次 load/verify 使用的归档摘要：
//
//   - --sha256 优先；
//   - 其次读取 <archive>.sha256（sha256sum 格式）。文件不存在按"没有"处理；
//     文件存在但格式不对直接报错——一个坏掉的 sidecar 往往意味着归档与摘要
//     来自不同的产物，不能静默跳过校验；
//   - 两者都没有：默认拒绝。allowUnverified=true 时放行并告警。
//
// 返回的摘要已经规范化；为空只可能发生在 allowUnverified 放行时。
func resolveArchiveDigest(archivePath, shaFlag string, allowUnverified bool, opts *options.GlobalOptions) (string, error) {
	expected := strings.TrimSpace(shaFlag)
	if expected != "" {
		return artifact.NormalizeDigest(expected)
	}
	sidecar, err := readDigestSidecar(archivePath + ".sha256")
	if err != nil {
		// 不是"不存在"的读取失败与格式错误同样处理：宁可让 operator 修好
		// sidecar 或显式 --sha256，也不在摘要状态不明时继续。
		if allowUnverified {
			opts.ReporterOrDiscard().Warnf("failed to read %s.sha256 (%v); continuing with --allow-unverified and not verifying the archive digest", archivePath, err)
			return "", nil
		}
		return "", fmt.Errorf("artifact: %s.sha256 is not usable: %w; pass a digest with --sha256, or confirm the archive is trusted and add --allow-unverified", archivePath, err)
	}
	if sidecar != "" {
		return sidecar, nil
	}
	if !allowUnverified {
		return "", fmt.Errorf("artifact: archive %s %w (no --sha256 and no .sha256 alongside): "+
			"use --sha256 <digest> or put the .sha256 generated by pack next to the archive; if you trust the archive, add --allow-unverified", archivePath, errNoDigest)
	}
	opts.ReporterOrDiscard().Warnf("Unverified archive digest for %s (--allow-unverified): make sure the archive comes from a trusted source", archivePath)
	return "", nil
}

// warnMaterialMismatch 只读对比 cluster.yaml 生效 BOM 算出的物料 key，不改变导入决策。
// 没有 cluster.yaml（构建机、临时目录）时静默跳过。
func warnMaterialMismatch(opts *options.GlobalOptions, meta *artifact.Meta) {
	cfg, exists := opts.ClusterConfigPath()
	if !exists {
		return
	}
	cluster, err := opts.LoadCluster()
	if err != nil {
		opts.ReporterOrDiscard().Warnf("failed to read %s; skipping the release consistency check: %v", cfg, err)
		return
	}
	b, err := opts.EffectiveBOM(cluster)
	if err != nil {
		opts.ReporterOrDiscard().Warnf("failed to resolve the effective BOM for %s; skipping the material consistency check: %v", cfg, err)
		return
	}
	key, err := material.KeyForNode(b)
	if err != nil {
		opts.ReporterOrDiscard().Warnf("failed to compute the material key for %s; skipping the material consistency check: %v", cfg, err)
		return
	}
	if meta.Material() != key {
		opts.ReporterOrDiscard().Warnf(
			"artifact material=%s, cluster.yaml effective material=%s; init/join will look for the latter; make sure this is intentional",
			meta.Material(), key)
	}
}
