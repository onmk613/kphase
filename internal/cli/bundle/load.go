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
)

const loadLong = `从本地 .tar.zst 导入物料库。

归档必须包含 meta.json；导入按 release 落到 /usr/local/kphase/artifacts/<release>。
物料部分只做导入：release/arch/images 全部以归档 meta 为准，不联网、不构建、不选镜像。
--dry-run 只报告将写入的位置，不落盘。
--check 只校验归档完整性（不写物料库、不加锁），等价于原来的 bundle verify <archive>。

本命令只导入物料，不改写本机 cluster.yaml：配置由 init/join 的 -f 或集群引导参数
写入。已有本机配置时，导入前后都不会被覆盖。

归档摘要默认必须校验：按 --sha256，或读取 pack 生成在归档旁的 <archive>.sha256。
两者都没有时默认拒绝导入——物料里的二进制会直接进 /usr/local/bin，来路不明的包
不能靠"没有摘要"蒙混过关。确认归档可信时用 --allow-unverified 显式放行（会告警）。
整个导入过程持有数据目录的写锁，不会与 init/join/reset 并发写物料库。

归档由 kphase bundle pack（或 make dist）生成；多个 release 可以在同一物料库并存。`

// errNoDigest 是"没有可用摘要"的默认拒绝；--allow-unverified 显式放行。
var errNoDigest = errors.New("没有可校验的摘要")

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
		Short: "从本地归档导入物料库",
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
	cmd.Flags().StringVar(&sha256, "sha256", "", "归档的期望 sha256（默认读取同目录 .sha256）")
	cmd.Flags().BoolVar(&noArch, "no-arch", false, "跳过归档目标架构检查")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "重新解包已存在的 release 物料目录")
	cmd.Flags().BoolVar(&allowUnverified, "allow-unverified", false, "没有摘要时也允许导入（显式承担风险；会告警）")
	cmd.Flags().BoolVar(&check, "check", false, "只校验归档完整性，不导入（只读；校验失败返回非 0）")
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
		return fmt.Errorf("--check 只校验归档，不能与 --overwrite 同用")
	}
	meta, err := artifact.ReadMetaFromArchive(archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("artifact: 归档 %s 不存在；先在构建机执行 `kphase bundle pack`（或 make dist）生成并拷贝到本机", archivePath)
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
	warnReleaseMismatch(opts, meta)
	dest, err := releaseDir(opts, meta.Release)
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
		return fmt.Errorf("artifact: 导入 %s 失败: %w", archivePath, err)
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
			opts.ReporterOrDiscard().Warnf("读取 %s.sha256 失败（%v），按 --allow-unverified 继续且不校验归档摘要", archivePath, err)
			return "", nil
		}
		return "", fmt.Errorf("artifact: %s.sha256 不可用: %w；请用 --sha256 指定摘要，或确认归档可信后加 --allow-unverified", archivePath, err)
	}
	if sidecar != "" {
		return sidecar, nil
	}
	if !allowUnverified {
		return "", fmt.Errorf("artifact: 归档 %s %w（未传 --sha256，旁边也没有 .sha256）："+
			"请用 --sha256 <摘要> 或把 pack 生成的 .sha256 放在归档旁边；确认归档可信可加 --allow-unverified", archivePath, errNoDigest)
	}
	opts.ReporterOrDiscard().Warnf("未校验归档 %s 的摘要（--allow-unverified）：请确认归档来自可信渠道", archivePath)
	return "", nil
}

// warnReleaseMismatch 只读对比 cluster.yaml 的生效 release，不改变导入决策。
// 没有 cluster.yaml（构建机、临时目录）时静默跳过。
func warnReleaseMismatch(opts *options.GlobalOptions, meta *artifact.Meta) {
	cfg, exists := opts.ClusterConfigPath()
	if !exists {
		return
	}
	cluster, err := opts.LoadCluster()
	if err != nil {
		opts.ReporterOrDiscard().Warnf("读取 %s 失败，跳过 release 一致性检查: %v", cfg, err)
		return
	}
	b, err := opts.EffectiveBOM(cluster)
	if err != nil {
		opts.ReporterOrDiscard().Warnf("解析 %s 的生效 BOM 失败，跳过 release 一致性检查: %v", cfg, err)
		return
	}
	if meta.Release != b.Release {
		opts.ReporterOrDiscard().Warnf(
			"物料 release=%s，cluster.yaml 生效 release=%s；init/join 仍会使用后者，请确认这是预置而非误装",
			meta.Release, b.Release)
	}
}
