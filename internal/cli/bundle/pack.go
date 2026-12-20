package bundle

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/pack"
)

const packLong = `Fetch artifacts according to the BOM and write an archive that can be loaded directly (the only entry point for building bundles).

By default a lite bundle is produced (no OCI images); add --images for the full bundle.
Archive file name: kphase-<release>-<os>-<arch>.tar.zst (lite bundles have a -lite suffix).
Default target is linux/amd64; missing component artifacts are downloaded from the BOM source automatically (network required).
-f cluster.yaml controls version overrides; --bom replaces the component list and download URLs.

Directory boundaries: --cache-dir is the download cache root, isolated per release;
--out-dir receives only the final archive and .sha256; the output directory and that release's cache directory must not contain each other.
The cache is split by "component/arch/source hash": changing a BOM URL or component version naturally invalidates it;
--refresh forces ignoring existing component cache; --offline only allows using cache and fails when something is missing.
Cache hits and completed downloads are both validated: a single file must be an executable for the target architecture,
and an archive must be readable; an invalid entry counts as a miss and is downloaded again.

Download security: source only allows https (http for loopback addresses is the exception, for local mirrors or explicit injection);
redirects are limited to 5 hops and https->http downgrades are refused; a single component is capped at 4 GiB.
Internal plaintext mirrors require --allow-insecure-download explicitly.

Examples:
  kphase bundle pack                                  # lite bundle (default)
  kphase bundle pack --images                         # full bundle (fetches missing images over the network)
  kphase bundle pack --images --fetch-images=false    # only use the local image cache
  kphase bundle pack --arch linux/arm64
  kphase bundle pack --images -f cluster.yaml --out-dir /mnt/usb
  kphase bundle pack -f cluster.yaml --bom ./bom.yaml --refresh
  kphase bundle pack -f cluster.yaml --bom ./bom.yaml --offline
  kphase bundle pack --bom ./bom-internal.yaml --allow-insecure-download   # internal http mirror

After packing, verify and load:
  kphase bundle load dist/kphase-...tar.zst --check
  kphase bundle load dist/kphase-...tar.zst`

func newPackCmd(opts *options.GlobalOptions) *cobra.Command {
	return newPackCmdWith(opts, pack.Run)
}

// newPackCmdWith 用给定的打包入口构造命令。生产入口固定是 pack.Run；
// 抽出参数是为了让调用方能只验证 flag → pack.Options 的映射，
// 而不用真的下载/打包。
func newPackCmdWith(opts *options.GlobalOptions, run func(context.Context, pack.Options) ([]pack.Result, error)) *cobra.Command {
	var (
		arch           string
		outDir         string
		cacheDir       string
		images         bool
		fetchImage     bool
		bomPath        string
		refresh        bool
		offline        bool
		dryRun         bool
		created        string
		allowInsecureD bool
	)
	cmd := &cobra.Command{
		Use:   "pack",
		Short: "Fetch artifacts per the BOM and write a loadable archive",
		Long:  packLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// cluster.yaml 只用于版本覆盖与按组件镜像覆盖：没有也能打包。
			// 显式给了 -f 却读不出来时必须报错；默认路径不存在时只用内嵌 BOM。
			cfgPath, cfgExists := opts.ClusterConfigPath()
			if !cfgExists {
				cfgPath = ""
				opts.ReporterOrDiscard().Warnf("cluster.yaml not found; packing the default versions from the embedded BOM")
			}
			b, err := pack.EffectiveBOM(bomPath, cfgPath, func(w string) {
				opts.ReporterOrDiscard().Warnf("%s", w)
			})
			if err != nil {
				return err
			}
			if allowInsecureD {
				opts.ReporterOrDiscard().Warnf("--allow-insecure-download: allows downloading components over plaintext http; any hop on the path can replace the binary")
			}
			// 与 bundle list 共用同一套 --arch 解析/校验（只允许单架构、linux）。
			archName, err := resolveArch(b, arch)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("fetch-images") && !images {
				return fmt.Errorf("--fetch-images can only be used with --images")
			}
			if offline && cmd.Flags().Changed("fetch-images") && fetchImage {
				return fmt.Errorf("--offline conflicts with --fetch-images=true: offline mode does not pull images")
			}
			createdAt, err := packCreated(created)
			if err != nil {
				return err
			}
			var progress func(format string, args ...any)
			if p, ok := opts.ReporterOrDiscard().(interface {
				Progressf(format string, args ...any)
			}); ok {
				progress = p.Progressf
			}
			packOpts := pack.Options{
				BOM:                   b,
				Created:               createdAt,
				OutDir:                outDir,
				Archs:                 []string{archName},
				IncludeImages:         images,
				FetchImages:           fetchImage,
				CacheRoot:             cacheDir,
				Refresh:               refresh,
				Offline:               offline,
				AllowInsecureDownload: allowInsecureD,
				Reporter:              opts.ReporterOrDiscard().Infof,
				Progress:              progress,
			}
			if dryRun {
				plan, err := pack.PlanPack(packOpts)
				if err != nil {
					return err
				}
				return printPackPlan(cmd, opts, plan)
			}
			results, err := run(cmd.Context(), packOpts)
			if err != nil {
				return err
			}
			return printPackResult(cmd, opts, results)
		},
	}
	cmd.Flags().StringVar(&arch, "arch", "", "target architecture (default linux/amd64; one at a time, run once per architecture)")
	cmd.Flags().StringVar(&outDir, "out-dir", "dist", "archive output directory (only the final archive and .sha256 are written)")
	cmd.Flags().StringVar(&cacheDir, "cache-dir", "", "download cache root (isolated per release; defaults to the user cache)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "ignore existing component cache and download again (images still honor the OCI layout)")
	cmd.Flags().BoolVar(&offline, "offline", false, "use only the local cache; fail on missing components/images instead of using the network")
	cmd.Flags().BoolVar(&allowInsecureD, "allow-insecure-download", false, "allow plaintext http for component sources (https only by default, except loopback addresses)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only print the components/images and output paths to be used; no network, no writes")
	cmd.Flags().BoolVar(&images, "images", false, "build the full bundle with OCI images (default is a lite bundle)")
	cmd.Flags().BoolVar(&fetchImage, "fetch-images", true, "with --images: fetch missing images over the network (--fetch-images=false uses only the local cache)")
	cmd.Flags().StringVar(&bomPath, "bom", "", "override the built-in BOM (custom distributions/tests)")
	cmd.Flags().StringVar(&created, "created", "", "override the archive creation time (RFC3339) for reproducible builds (SOURCE_DATE_EPOCH is also supported)")
	// 造包没有确认环节，也没有覆盖语义：不挂 --assume-yes/--overwrite 这类假开关。
	return options.Add(cmd, opts, options.ConfigFlag|options.OutputFlag|options.DataDirFlag)
}

func printPackResult(cmd *cobra.Command, opts *options.GlobalOptions, results []pack.Result) error {
	out := cmd.OutOrStdout()
	payload := make([]map[string]any, 0, len(results))
	for _, r := range results {
		payload = append(payload, map[string]any{
			"release": r.Meta.Release,
			"arch":    r.Meta.Arch,
			"archive": r.Archive,
			"sha256":  r.SHA256,
			"size":    r.Size,
		})
	}
	return utils.Print(out, opts.Output, payload, func(w io.Writer) error {
		for _, r := range results {
			_, _ = fmt.Fprintf(w, "Archive: %s\n  arch: %s  size: %.1f MiB\n  sha256: %s\n",
				r.Archive, r.Meta.Arch, float64(r.Size)/(1<<20), r.SHA256)
		}
		if len(results) > 0 {
			_, _ = fmt.Fprintln(w, "\nNext steps:")
			for _, r := range results {
				_, _ = fmt.Fprintf(w, "  Verify: kphase bundle load %s --check\n", r.Archive)
				_, _ = fmt.Fprintf(w, "  Load:   kphase bundle load %s\n", r.Archive)
			}
		}
		return nil
	})
}

// printPackPlan 输出 --dry-run 的计划：组件缓存状态、镜像状态与归档路径。
func printPackPlan(cmd *cobra.Command, opts *options.GlobalOptions, plan *pack.Plan) error {
	return utils.Print(cmd.OutOrStdout(), opts.Output, plan, func(w io.Writer) error {
		_, _ = fmt.Fprint(w, term.KeyValuesAligned(map[string]string{
			"release":       plan.Release,
			"platform":      plan.OS + "/" + strings.Join(plan.Archs, ","),
			"outputDir":     plan.OutDir,
			"cacheRoot":     plan.CacheRoot,
			"includeImages": term.YesNo(plan.IncludeImages),
			"offline":       term.YesNo(plan.Offline),
		}))
		rows := make([][]string, 0, len(plan.Components))
		for _, c := range plan.Components {
			rows = append(rows, []string{c.Arch, c.Name, c.Category, c.Version, c.Action, c.Source})
		}
		_, _ = fmt.Fprint(w, term.Table([]string{"ARCH", "COMPONENT", "CATEGORY", "VERSION", "LOCAL", "SOURCE"}, rows))
		if len(plan.Images) > 0 {
			imgRows := make([][]string, 0, len(plan.Images))
			for _, img := range plan.Images {
				imgRows = append(imgRows, []string{img.Arch, img.Reference, img.Action})
			}
			_, _ = fmt.Fprint(w, term.Table([]string{"ARCH", "IMAGE", "LOCAL"}, imgRows))
		}
		for _, archive := range plan.Archives {
			_, _ = fmt.Fprintf(w, "Would write: %s (and .sha256)\n", archive)
		}
		return nil
	})
}

// packCreated 解析 --created / SOURCE_DATE_EPOCH，让同一份物料得到稳定的
// meta.json 与 tar mtime；未设置时保持 time.Now（普通用户不需要关心）。
func packCreated(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("SOURCE_DATE_EPOCH"))
		if raw == "" {
			return time.Time{}, nil
		}
		sec, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("SOURCE_DATE_EPOCH is not a Unix timestamp: %w", err)
		}
		return time.Unix(sec, 0).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("--created must be an RFC3339 time: %w", err)
	}
	return t.UTC(), nil
}
