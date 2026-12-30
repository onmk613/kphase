package pack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/ocilayout"
)

// Options 配置一次打包。
type Options struct {
	// BOM 是版本来源；为 nil 时使用内置 BOM。
	BOM *bom.BOM
	// OutDir 只接收最终归档与 .sha256；为空时使用 dist。
	OutDir string
	// Archs 是目标架构列表（amd64/arm64）；为空时取 linux/amd64。
	Archs []string
	// IncludeImages 把 OCI layout 打进归档。默认 false（轻量包）。
	IncludeImages bool
	// FetchImages 在 IncludeImages 时从镜像仓库补齐缺失的 OCI layout（需要网络）。
	FetchImages bool
	// ImagesDir 是源 OCI layout；为空表示 <CacheRoot>/<release>/images。
	ImagesDir string
	// CacheRoot 是下载缓存根目录；实际按 <CacheRoot>/<release> 隔离。
	// 为空时使用用户缓存。
	CacheRoot string
	// Refresh 为 true 时忽略已有组件缓存，重新下载。
	Refresh bool
	// Offline 为 true 时只用本地缓存；缺失组件/镜像直接报错，不创建网络下载器。
	Offline bool
	// AllowInsecureDownload 允许组件 source 使用明文 http（非回环地址）。
	// 默认只允许 https；CLI 的 --allow-insecure-download。只影响默认下载器，
	// 调用方自己传入 Downloader 时由其自行决定。
	AllowInsecureDownload bool
	// Downloader 拉取缺失的组件归档；为 nil 时使用默认 HTTP 下载器。
	Downloader artifact.Downloader
	// Reporter 接收进度行；nil 时静默。
	Reporter artifact.Reporter
	// Progress 接收可原地刷新的下载进度行（例如 output.Console.Progressf）。
	// nil 时退回 Reporter 的逐行进度。
	Progress func(format string, args ...any)
	// Created 是归档内容的创建时间；零值表示用当前时间。
	// CLI 的 --created / SOURCE_DATE_EPOCH 把它固定下来，保证可复现构建。
	Created time.Time
}

// allowedOS 是 --arch 里允许出现的 OS 前缀。
var allowedOS = map[string]bool{DefaultOS: true}

// resolvedOptions 是补齐默认值、做完互斥校验后的打包参数。
// 把"解析/校验"从 Run 的主循环里分离出来，Run 只负责按架构执行。
type resolvedOptions struct {
	Options
	bom       *bom.BOM
	osName    string
	arches    []string
	outDir    string
	cacheRoot string
	download  artifact.Downloader
	report    artifact.Reporter
	imgDir    string
}

// resolvePackOptions 补齐默认值、校验架构与互斥开关、准备输出目录。
// dryRun=true（PlanPack）时不建输出目录、不创建下载器。
func resolvePackOptions(opts Options, dryRun bool) (*resolvedOptions, error) {
	b := opts.BOM
	if b == nil {
		loaded, err := bom.Load()
		if err != nil {
			return nil, fmt.Errorf("artifact: failed to read built-in BOM: %w", err)
		}
		b = loaded
	}
	osName := DefaultOS
	arches := opts.Archs
	if len(arches) == 0 {
		arches = []string{DefaultArch}
	}
	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		outDir = "dist"
	}

	// 缓存根目录和输出目录是两条独立的边界：
	//   <cache-root>/<release>/<component>/<arch>/<source-hash>, images  只放下载物
	//   <out-dir>/kphase-...tar.zst[.sha256]                   只放最终产物
	cacheRoot := strings.TrimSpace(opts.CacheRoot)
	if cacheRoot == "" {
		cacheRoot = DefaultCacheRoot()
	}
	releaseCache := filepath.Join(cacheRoot, b.Release)

	for _, arch := range arches {
		if !b.SupportsArch(arch) {
			return nil, fmt.Errorf("architecture %q is not in the BOM arch list (%s)", arch, strings.Join(b.Arch, ", "))
		}
	}
	if opts.Offline && opts.Refresh {
		return nil, fmt.Errorf("--offline and --refresh cannot be used together")
	}
	if opts.Offline {
		// 离线模式只允许用缓存；镜像也不能现场拉取。
		opts.FetchImages = false
	}
	if err := ensureSeparateDirs(outDir, releaseCache); err != nil {
		return nil, err
	}
	if !dryRun {
		if err := prepareOutDir(outDir); err != nil {
			return nil, err
		}
	}
	download := opts.Downloader
	if download == nil && !opts.Offline && !dryRun {
		http := artifact.NewHTTPDownloader()
		http.AllowInsecure = opts.AllowInsecureDownload
		download = http
	}
	report := opts.Reporter
	report.Reportf("cache root %s (using %s)", cacheRoot, releaseCache)
	report.Reportf("output directory %s (only archives and .sha256 are written)", outDir)

	imgDir := strings.TrimSpace(opts.ImagesDir)
	if imgDir == "" && opts.IncludeImages {
		imgDir = filepath.Join(releaseCache, artifact.DirImages)
	}
	return &resolvedOptions{
		Options: opts, bom: b, osName: osName, arches: arches, outDir: outDir,
		cacheRoot: cacheRoot, download: download,
		report: report, imgDir: imgDir,
	}, nil
}

// Run 按 Options 打包（可多架构），返回每个架构的产物。
// 只读计划（不联网、不写盘）用 PlanPack；这里没有 DryRun 开关。
func Run(ctx context.Context, opts Options) ([]Result, error) {
	r, err := resolvePackOptions(opts, false)
	if err != nil {
		return nil, err
	}
	report := r.report
	refs := imageRefs(r.bom)
	// --fetch-images=false 时在下载组件之前先确认镜像已在缓存里，避免白下载。
	if r.IncludeImages && !r.FetchImages {
		if err := ensureImagesCached(r.imgDir, refs, r.osName, r.arches); err != nil {
			return nil, err
		}
	}

	var out []Result
	for _, arch := range r.arches {
		platform := r.osName + "/" + arch
		if r.IncludeImages && r.FetchImages && len(refs) > 0 {
			if missing := missingImageRefs(r.imgDir, refs, platform); len(missing) > 0 {
				report.Reportf("pulling %d images into %s (%s)", len(missing), r.imgDir, platform)
				if err := ocilayout.SaveImages(ctx, missing, r.imgDir, platform); err != nil {
					return nil, err
				}
			} else {
				report.Reportf("OCI layout already contains all %d images; skipping pull", len(refs))
			}
		}
		report.Reportf("packing %s/%s", r.osName, arch)
		res, err := Package(ctx, PackageOptions{
			BOM:           r.bom,
			CacheRoot:     r.cacheRoot,
			Refresh:       r.Refresh,
			OutDir:        r.outDir,
			Arch:          arch,
			OS:            r.osName,
			IncludeImages: r.IncludeImages,
			ImagesDir:     r.imgDir,
			Downloader:    r.download,
			Reporter:      report,
			Progress:      r.Progress,
			Created:       r.Created,
		})
		if err != nil {
			return out, err
		}
		out = append(out, *res)
	}
	return out, nil
}

// prepareOutDir 在下载/组装之前确认输出目录存在且可写。
func prepareOutDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return fmt.Errorf("artifact: output directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("artifact: failed to create output directory %s: %w", dir, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("artifact: failed to check output directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("artifact: output path %s is not a directory", dir)
	}
	f, err := os.CreateTemp(dir, ".kphase-write-test-*")
	if err != nil {
		return fmt.Errorf("artifact: output directory %s is not writable: %w", dir, err)
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("artifact: output directory %s is not writable: %w", dir, err)
	}
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("artifact: failed to remove temporary file in output directory %s: %w", dir, err)
	}
	return nil
}

// ensureSeparateDirs 拒绝输出目录与 release 缓存目录相同或互相包含，保证两者边界清晰。
func ensureSeparateDirs(outDir, cacheDir string) error {
	outAbs, err := filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("artifact: failed to resolve output directory %s: %w", outDir, err)
	}
	cacheAbs, err := filepath.Abs(cacheDir)
	if err != nil {
		return fmt.Errorf("artifact: failed to resolve cache directory %s: %w", cacheDir, err)
	}
	if pathWithin(outAbs, cacheAbs) || pathWithin(cacheAbs, outAbs) {
		return fmt.Errorf(
			"artifact: --out-dir and the cache directory must not be the same or contain each other (out-dir=%s, cache=%s); archives are written only to --out-dir, downloads only to --cache-dir",
			outAbs, cacheAbs)
	}
	return nil
}

// pathWithin 报告 child 是否等于 parent 或位于 parent 之下。
func pathWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// imageRefs 返回本次打包需要的镜像引用（已去重、排序）。
func imageRefs(b *bom.BOM) []string {
	if b == nil {
		return nil
	}
	images := b.Images()
	refs := make([]string, 0, len(images))
	for _, img := range images {
		refs = append(refs, img.Reference())
	}
	return refs
}

// ensureImagesCached 在禁止联网拉取时预先检查每个架构的镜像是否齐全。
func ensureImagesCached(dir string, refs []string, osName string, arches []string) error {
	if len(refs) == 0 {
		return nil
	}
	var missing []string
	for _, arch := range arches {
		platform := osName + "/" + arch
		for _, ref := range missingImageRefs(dir, refs, platform) {
			missing = append(missing, ref+" ("+platform+")")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf(
		"artifact: cache %s is missing %d of the required images; use --fetch-images=true (the default) to let pack pull them, or put the OCI layout in that directory first: %s",
		dir, len(missing), strings.Join(missing, ", "))
}

// EffectiveBOM 返回应用了 cluster.yaml 版本覆盖的 BOM。
// cluster.yaml 是版本覆盖的唯一入口：k8s 用顶层 kubernetesVersion，
// 非 k8s 组件用各自的 version 字段覆盖；--bom 只替换组件列表与获取 URL。
// warn 接收版本覆盖产生的告警（调用方决定输出到 reporter 还是 stderr）；
// 为 nil 时静默。
func EffectiveBOM(bomPath, clusterPath string, warn func(string)) (*bom.BOM, error) {
	b, err := bom.Load()
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to read built-in BOM: %w", err)
	}
	if bomPath != "" {
		data, err := os.ReadFile(bomPath)
		if err != nil {
			return nil, err
		}
		parsed, err := bom.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", bomPath, err)
		}
		b = parsed
	}
	if clusterPath == "" {
		return b, nil
	}
	data, err := os.ReadFile(clusterPath)
	if err != nil {
		return nil, err
	}
	cluster, err := clusterconfig.LoadCluster(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", clusterPath, err)
	}
	return bom.ApplyClusterOverrides(b, cluster, warn)
}

// ParseArchSpec 解析 "linux/amd64"、"amd64" 或逗号分隔的架构列表。
// 返回去重后的 (os, []arch)。只接受 DefaultOS（linux）；列表里出现多个
// 不同 OS 直接报错——以前后者会静默覆盖前者。
func ParseArchSpec(spec string) (osName string, archs []string, err error) {
	osName = DefaultOS
	seen := map[string]bool{}
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i := strings.Index(part, "/"); i >= 0 {
			partOS := strings.TrimSpace(part[:i])
			part = strings.TrimSpace(part[i+1:])
			if partOS != "" {
				if !allowedOS[partOS] {
					return "", nil, fmt.Errorf("target OS %q is not supported; only %s is supported", partOS, DefaultOS)
				}
				if partOS != osName {
					return "", nil, fmt.Errorf("only one OS can be specified at a time (%s and %s); run --arch separately for each", osName, partOS)
				}
				osName = partOS
			}
		}
		if part == "" {
			return "", nil, fmt.Errorf("architecture is empty")
		}
		if seen[part] {
			continue
		}
		seen[part] = true
		archs = append(archs, part)
	}
	if len(archs) == 0 {
		archs = []string{DefaultArch}
	}
	return osName, archs, nil
}

// missingImageRefs 返回 layout 里还没有的引用（按引用 + 平台判断）。
func missingImageRefs(dir string, refs []string, platform string) []string {
	existing, _ := ocilayout.ReadIndex(dir)
	var out []string
	for _, ref := range refs {
		present := false
		for _, e := range existing {
			// 平台比较走 ocilayout.PlatformMatches：请求的 os/arch 不带 variant
			// 时忽略条目 variant（linux/arm64 匹配 linux/arm64/v8），没有记录
			// platform 的旧 layout 条目按"任意平台"处理。
			if e.Reference == ref && ocilayout.PlatformMatches(e.Platform, platform) {
				present = true
				break
			}
		}
		if !present {
			out = append(out, ref)
		}
	}
	return out
}
