package pack

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Builder 是写入 meta.json 的 builder 字段（信息来源，不参与校验）。
// 造包入口只有 `kphase bundle pack`，因此这里就是 kphase。
const Builder = "kphase"

// DefaultArch 是库层未指定 Arch 时的默认目标架构，与 CLI 的默认值一致：
// 绝大多数场景是 linux/amd64，需要别的架构显式传 --arch。
// 注意这是"打包机的架构无关"的默认：在 arm64 机器上打包也默认出 amd64 包，
// 归档名与 meta 都带 arch，bundle load 会按节点平台拒绝装错的包。
const DefaultArch = "amd64"

// DefaultOS 是唯一支持的目标 OS。
const DefaultOS = "linux"

// ErrMaterialMissing 在组件归档既不在缓存中、也无法下载时返回。
var ErrMaterialMissing = errors.New("artifact: component artifacts missing from cache")

// PackageOptions 配置一次单架构打包。
type PackageOptions struct {
	// BOM 是版本来源；为 nil 时使用内置 BOM。
	BOM *bom.BOM
	// CacheRoot 是下载缓存根目录（组件归档 + OCI layout）；为空时使用用户缓存。
	// 实际按 <CacheRoot>/<release> 隔离，避免不同 release 共用同一份镜像 layout。
	CacheRoot string
	// Refresh 为 true 时忽略已有组件缓存，重新下载。
	Refresh bool
	// OutDir 只接收最终归档与 .sha256；为空时使用当前目录。
	// 组装暂存目录也建在这里（同一文件系统），避免把几 GiB 物料写进 tmpfs。
	OutDir string
	// Arch 是目标架构：amd64 或 arm64；为空时默认 DefaultArch。
	Arch string
	// OS 是目标操作系统；默认为 linux。
	OS string
	// IncludeImages 把 OCI layout 打进归档。
	IncludeImages bool
	// ImagesDir 是源 OCI layout；为空表示 <CacheRoot>/<release>/images。
	ImagesDir string
	// Downloader 拉取缺失的组件归档；为 nil 表示"仅用缓存"。
	Downloader artifact.Downloader
	// Reporter 接收进度行（可选）。
	Reporter artifact.Reporter
	// Progress 接收可原地刷新的下载进度行；nil 时退回 Reporter 的逐行进度。
	Progress func(format string, args ...any)
	// Created 是 meta 时间戳；零值表示用当前时间。
	// CLI 的 --created / SOURCE_DATE_EPOCH 把它固定下来，保证可复现构建。
	Created time.Time
}

// Result 是一次打包的产物。
type Result struct {
	Meta    *artifact.Meta
	Archive string
	SHA256  string
	Size    int64
}

// resolvedPackageOptions 是应用默认值后的 PackageOptions。
type resolvedPackageOptions struct {
	PackageOptions
	bom         *bom.BOM
	cacheDir    string // 全局下载缓存目录（按 source hash，不按 release 隔离）
	materialKey string // 物料身份（见 internal/material）
	staging     string
	// fetchedSources 记录本次运行已经下载/校验过的来源，避免多个组件共享同一个
	// 归档时在 --refresh 下重复下载。
	fetchedSources map[string]bool
}

// placedFile 记录一个物料文件所属的组件与类别。
type placedFile struct {
	Component string
	Category  string
}

// Package 从本地缓存（必要时下载）组装一个 release/arch 的物料并写出归档。
// 归档是“全量”的：BOM 里所有有 Source 的组件都会进包，不按 cluster.yaml 裁剪。
// cluster.yaml 只在打包前决定版本（kubernetesVersion / 各组件的 version）。
func Package(ctx context.Context, opts PackageOptions) (*Result, error) {
	o, err := resolvePackageOptions(opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if o.staging != "" {
			_ = os.RemoveAll(o.staging)
		}
	}()

	o.Reporter.Reportf("release %s, architecture %s/%s, output %s", o.bom.Release, o.OS, o.Arch, o.OutDir)
	placed := make(map[string]placedFile)
	if err := o.collectComponents(ctx, placed); err != nil {
		return nil, err
	}
	var images []artifact.ImageEntry
	if o.IncludeImages {
		images, err = o.collectImages()
		if err != nil {
			return nil, err
		}
	}
	meta, err := o.buildMeta(placed, images)
	if err != nil {
		return nil, err
	}
	out := filepath.Join(o.OutDir, artifact.ArchiveName(o.materialKey, o.OS, o.Arch, o.IncludeImages))
	o.Reporter.Reportf("writing archive %s (%d files, %.1f MiB)", out, len(meta.Files), float64(meta.TotalSize())/(1<<20))
	// 归档边生成边写临时文件，成功后原子改名；失败不会在输出目录留下半截文件。
	if err := fsutil.WriteStreamingAtomic(out, 0o644, func(w io.Writer) error {
		return artifact.WriteArchive(w, meta, o.staging)
	}); err != nil {
		return nil, fmt.Errorf("artifact: failed to write archive %s: %w", out, err)
	}
	sum, err := fsutil.SHA256File(out)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(out)
	if err != nil {
		return nil, err
	}
	sidecar := strings.TrimPrefix(sum, "sha256:") + "  " + filepath.Base(out) + "\n"
	if err := fsutil.WriteFileAtomic(out+".sha256", []byte(sidecar), 0o644); err != nil {
		return nil, fmt.Errorf("artifact: failed to write %s.sha256: %w", out, err)
	}
	o.Reporter.Reportf("generated %s (%s, %d bytes)", out, sum, info.Size())
	res := &Result{Meta: meta, Archive: out, SHA256: sum, Size: info.Size()}
	return res, nil
}

// resolvePackageOptions 校验选项并应用默认值。
func resolvePackageOptions(opts PackageOptions) (*resolvedPackageOptions, error) {
	o := &resolvedPackageOptions{PackageOptions: opts}
	if o.BOM == nil {
		loaded, err := bom.Load()
		if err != nil {
			return nil, fmt.Errorf("artifact: failed to read built-in BOM: %w", err)
		}
		o.BOM = loaded
	}
	o.bom = o.BOM
	if o.Arch == "" {
		o.Arch = DefaultArch
	}
	if !o.bom.SupportsArch(o.Arch) {
		return nil, fmt.Errorf("artifact: architecture %q is not in the BOM arch list (%s)", o.Arch, strings.Join(o.bom.Arch, ", "))
	}
	if o.OS == "" {
		o.OS = DefaultOS
	}
	if o.OS != DefaultOS {
		return nil, fmt.Errorf("artifact: target OS %q is not supported; only %s is supported", o.OS, DefaultOS)
	}
	o.CacheRoot = strings.TrimSpace(o.CacheRoot)
	if o.CacheRoot == "" {
		o.CacheRoot = DefaultCacheRoot()
	}
	o.cacheDir = o.CacheRoot
	if o.OutDir == "" {
		o.OutDir = "."
	}
	if o.IncludeImages && o.ImagesDir == "" {
		o.ImagesDir = filepath.Join(o.cacheDir, artifact.DirImages)
	}
	key, err := material.Key(o.bom, o.OS, o.Arch)
	if err != nil {
		return nil, err
	}
	o.materialKey = key
	if o.Created.IsZero() {
		o.Created = time.Now().UTC()
	} else {
		o.Created = o.Created.UTC()
	}
	// 先确认输出目录可用，再开始收集/下载物料：避免下载完才在最后一步失败。
	// 暂存目录与归档同在 OutDir：同一个文件系统才能原子改名，也不会把几 GiB
	// 物料压进可能是 tmpfs 的系统临时目录。
	if err := os.MkdirAll(o.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("artifact: failed to create output directory %s: %w", o.OutDir, err)
	}
	dir, err := os.MkdirTemp(o.OutDir, ".kphase-pack-staging-*")
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to create staging directory in %s: %w", o.OutDir, err)
	}
	o.staging = dir
	o.fetchedSources = make(map[string]bool)
	return o, nil
}

// DefaultCacheRoot 返回默认的下载缓存根目录。
// 缓存按 source URL 的哈希全局共享（不再按 release 分层）：单文件在
// <root>/<component>/<arch>/<source-hash>，多组件共享的归档在
// <root>/_sources/<arch>/<source-hash>，镜像在 <root>/images。
// 同一份组件在多个物料之间共用缓存，版本号变化不会导致重新下载。
func DefaultCacheRoot() string {
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "kphase", "pack")
	}
	return filepath.Join(os.TempDir(), "kphase-pack-cache")
}

// collectComponents 把每个可下载组件的二进制物化到 staging/bin/<category>/<name>。
// 每个放进物料的二进制都要过 CheckExecutable：缓存文件、下载结果、归档成员
// 都可能是错的架构（典型是 mirror 把 amd64 的内容放在 arm64 的 URL 下），
// 必须在造包时就拦住，不能等到 bundle verify 才发现。
// componentSourceMember 是一个组件在某个共享来源里的提取需求。
type componentSourceMember struct {
	name     string
	category string
	binaries []string
}

// sourceGroup 是按来源归档分组的组件。多个组件指向同一个 .tar.gz 时只下载一次、
// 只解压一次；单文件来源每个组件仍是一个独立分组。
type sourceGroup struct {
	src     string
	cache   string
	kind    sourceKind
	members []componentSourceMember
}

func (g sourceGroup) label() string {
	if len(g.members) == 1 {
		return g.members[0].name
	}
	return filepath.Base(g.cache)
}

func (o *resolvedPackageOptions) collectComponents(ctx context.Context, placed map[string]placedFile) error {
	groups, order, err := o.sourceGroups(ctx)
	if err != nil {
		return err
	}
	for i, key := range order {
		if err := o.placeSourceGroup(ctx, i, groups[key], placed); err != nil {
			return err
		}
	}
	// 兜底清理：正常路径已逐个来源删除，这里处理中途失败的残留。
	if err := os.RemoveAll(filepath.Join(o.staging, ".extract")); err != nil {
		return fmt.Errorf("artifact: failed to clean up extraction staging directory: %w", err)
	}
	return nil
}

// sourceGroups 按来源归档把组件分组。先统计每个来源被多少组件使用：只有共享
// 归档才切到 _sources 缓存，单组件归档（containerd/etcd/CNI）继续用按组件缓存。
func (o *resolvedPackageOptions) sourceGroups(ctx context.Context) (map[string]*sourceGroup, []string, error) {
	sourceCounts, err := sharedSourceCounts(o.bom, o.Arch)
	if err != nil {
		return nil, nil, err
	}
	groups := make(map[string]*sourceGroup)
	var order []string
	for _, name := range o.bom.Names() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		c := o.bom.Components[name]
		if c.Source == "" || len(c.Binaries) == 0 {
			continue
		}
		src, err := o.bom.SourceURL(name, o.Arch)
		if err != nil {
			return nil, nil, err
		}
		shared := sourceCounts[src] > 1
		_, kind, cache, err := o.componentSource(name, shared)
		if err != nil {
			return nil, nil, err
		}
		g := groups[cache]
		if g == nil {
			g = &sourceGroup{src: src, cache: cache, kind: kind}
			groups[cache] = g
			order = append(order, cache)
		}
		g.members = append(g.members, componentSourceMember{name: name, category: c.Category, binaries: c.Binaries})
	}
	return groups, order, nil
}

// sharedSourceCounts 统计每个来源 URL 被多少组件使用：只有共享归档才切到
// _sources 缓存，单组件归档继续用按组件缓存。
func sharedSourceCounts(b *bom.BOM, arch string) (map[string]int, error) {
	counts := make(map[string]int)
	for _, name := range b.Names() {
		c := b.Components[name]
		if c.Source == "" || len(c.Binaries) == 0 {
			continue
		}
		src, err := b.SourceURL(name, arch)
		if err != nil {
			return nil, err
		}
		counts[src]++
	}
	return counts, nil
}

// placeSourceGroup 物化一个来源分组里的全部二进制。
func (o *resolvedPackageOptions) placeSourceGroup(ctx context.Context, index int, g *sourceGroup, placed map[string]placedFile) error {
	if err := o.ensureCached(ctx, g.label(), g.src, g.kind, g.cache); err != nil {
		return err
	}
	if g.kind == sourceSingle {
		m := g.members[0]
		if len(m.binaries) != 1 {
			return fmt.Errorf("component %s: has %d binaries but source %s is not an archive; cannot package", m.name, len(m.binaries), g.cache)
		}
		rel := artifact.BundlePath(m.category, m.binaries[0])
		return o.placeBinary(m.name, m.category, m.binaries[0], g.cache, rel, placed)
	}

	// 同一个归档可能服务多个组件：一次解压出所有组件需要的成员。
	extractDir := filepath.Join(o.staging, ".extract", fmt.Sprintf("source-%d", index))
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return fmt.Errorf("artifact: failed to create staging directory %s: %w", extractDir, err)
	}
	extracted, err := extractArchiveMembers(g.cache, g.kind, wantedMembers(g.members), extractDir)
	if err != nil {
		return fmt.Errorf("source %s: %w", g.src, err)
	}
	if err := o.placeExtracted(g, extracted, placed); err != nil {
		return err
	}
	if err := os.RemoveAll(extractDir); err != nil {
		return fmt.Errorf("artifact: failed to clean up extraction staging directory for source %s (%s): %w", g.src, extractDir, err)
	}
	return nil
}

// wantedMembers 汇总一个来源分组里所有组件的二进制名（去重）。
func wantedMembers(members []componentSourceMember) []string {
	wanted := make([]string, 0, len(members))
	for _, m := range members {
		for _, bin := range m.binaries {
			if !slices.Contains(wanted, bin) {
				wanted = append(wanted, bin)
			}
		}
	}
	return wanted
}

// placeExtracted 把解压出的成员按组件放入物料。
func (o *resolvedPackageOptions) placeExtracted(g *sourceGroup, extracted map[string]string, placed map[string]placedFile) error {
	for _, m := range g.members {
		for _, bin := range m.binaries {
			srcPath, ok := extracted[bin]
			if !ok {
				return fmt.Errorf("component %s: source %s does not contain %s", m.name, g.src, bin)
			}
			rel := artifact.BundlePath(m.category, bin)
			if err := o.placeBinary(m.name, m.category, bin, srcPath, rel, placed); err != nil {
				return err
			}
		}
	}
	return nil
}

// componentSource 返回组件的来源 URL、形态与缓存路径。
func (o *resolvedPackageOptions) componentSource(name string, shared bool) (string, sourceKind, string, error) {
	c := o.bom.Components[name]
	src, err := o.bom.SourceURL(name, o.Arch)
	if err != nil {
		return "", sourceSingle, "", err
	}
	kind, err := classifySource(src)
	if err != nil {
		return "", sourceSingle, "", fmt.Errorf("component %s: %w", name, err)
	}
	cache, err := CachePathForSource(o.cacheDir, name, c.Version, o.Arch, src, shared)
	if err != nil {
		return "", sourceSingle, "", err
	}
	return src, kind, cache, nil
}

// placeBinary 把 src 复制成物料里的 rel（bin/<category>/<bin>），并校验它是目标平台的可执行文件。
func (o *resolvedPackageOptions) placeBinary(component, category, bin, src, rel string, placed map[string]placedFile) error {
	dst := filepath.Join(o.staging, filepath.FromSlash(rel))
	if err := fsutil.CopyFileStreaming(src, dst, 0o755); err != nil {
		return fmt.Errorf("component %s: %w", component, err)
	}
	if err := artifact.CheckExecutable(dst, o.OS, o.Arch); err != nil {
		return fmt.Errorf("component %s: %s is not a %s/%s executable (source %s): %w",
			component, bin, o.OS, o.Arch, src, err)
	}
	placed[rel] = placedFile{Component: component, Category: category}
	return nil
}

// ensureCached 保证来源文件已缓存且可用；共享归档只在本次运行下载一次。
// 缓存命中不是免检：缓存文件可能是上次中断留下的半截文件、镜像站返回的
// HTML 错误页、或者错的架构。校验不过就当作未命中重新下载；没有下载器时
// 明确报"缓存损坏"而不是继续打包。
func (o *resolvedPackageOptions) ensureCached(ctx context.Context, label, src string, kind sourceKind, cached string) error {
	if o.fetchedSources[cached] {
		return nil
	}
	var cacheErr error
	if !o.Refresh {
		cacheErr = validateCached(cached, kind, o.OS, o.Arch)
		if cacheErr == nil {
			o.fetchedSources[cached] = true
			return nil
		}
		if fsutil.FileExists(cached) {
			o.Reporter.Reportf("%s cache file %s is unusable (%v); fetching again", label, cached, cacheErr)
		}
	}
	if o.Downloader == nil {
		reason := "does not exist"
		if fsutil.FileExists(cached) {
			reason = fmt.Sprintf("exists but is unusable (%v)", cacheErr)
		}
		if o.Refresh {
			reason = "ignored by --refresh"
		}
		return fmt.Errorf("%w: %s cache file %s %s, and no downloader is configured",
			ErrMaterialMissing, label, cached, reason)
	}
	if o.Refresh {
		o.Reporter.Reportf("refreshing source %s (%s)", label, src)
	} else {
		o.Reporter.Reportf("downloading %s (%s)", label, src)
	}
	var last artifact.DownloadProgress
	onProgress := func(p artifact.DownloadProgress) {
		last = p
		if o.Progress != nil {
			o.Progress("%s", downloadProgressBarMessage(p))
			return
		}
		o.Reporter.Reportf("%s", downloadProgressMessage(label, p))
	}
	if _, _, err := artifact.DownloadToFileWithProgress(ctx, o.Downloader, src, cached, onProgress); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if o.Progress != nil {
		// 终端进度条会被下一行正常日志清掉；再落一行不带控制字符的最终摘要，
		// 让日志/CI 中仍然能看到下载完成结果。
		o.Reporter.Reportf("%s", downloadProgressMessage(label, last))
	}
	// 下载完立刻校验：HTTP 200 的错误页、被截断的响应都要在这里暴露，
	// 不能等到 collectComponents 解包时才以"没有这个成员"的形式失败。
	if err := validateCached(cached, kind, o.OS, o.Arch); err != nil {
		return fmt.Errorf("downloaded content for %s is unusable (%s): %w", label, src, err)
	}
	o.fetchedSources[cached] = true
	return nil
}

// sourceKind 是组件来源的形态。
type sourceKind int

const (
	// sourceSingle 是单个可执行文件。
	sourceSingle sourceKind = iota
	// sourceTar 是未压缩的 tar 归档。
	sourceTar
	// sourceTarGzip 是 gzip 压缩的 tar 归档。
	sourceTarGzip
)

// classifySource 按 URL 的扩展名判断来源形态，并明确拒绝不支持的压缩格式。
// 以前 .tar.xz/.tar.zst/.zip 会被当成"单文件"整包塞进物料，现在直接报错：
// 要么改 BOM 用支持的格式，要么自己解开后以单文件形式提供。
func classifySource(rawURL string) (sourceKind, error) {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return sourceTarGzip, nil
	case strings.HasSuffix(lower, ".tar"):
		return sourceTar, nil
	}
	for _, suffix := range []string{".tar.xz", ".txz", ".tar.zst", ".tar.bz2", ".tar.lz4", ".zip"} {
		if strings.HasSuffix(lower, suffix) {
			return sourceSingle, fmt.Errorf("source %s is an unsupported archive format %q: only .tar.gz/.tgz/.tar or a single executable is supported", rawURL, suffix)
		}
	}
	return sourceSingle, nil
}

// CachePathForSource 返回组件来源的缓存路径。只有 shared=true 的归档来源才按
// URL+版本+架构共享；单文件来源与独占归档仍按组件隔离，避免无谓地让已有缓存失效。
func CachePathForSource(cacheDir, component, version, arch, rawURL string, shared bool) (string, error) {
	kind, err := classifySource(rawURL)
	if err != nil {
		return "", err
	}
	if shared && kind != sourceSingle {
		return artifact.SourceCachePath(cacheDir, version, arch, rawURL), nil
	}
	return artifact.ComponentCachePath(cacheDir, component, version, arch, rawURL), nil
}

// validateCached 检查缓存文件能不能用：普通文件、非空；单文件还必须是对目标
// 平台的可执行文件，归档必须能读出第一个 tar 头。
func validateCached(p string, kind sourceKind, osName, arch string) error {
	info, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}
	if info.Size() == 0 {
		return fmt.Errorf("file is empty")
	}
	if kind == sourceSingle {
		return artifact.CheckExecutable(p, osName, arch)
	}
	return probeTar(p, kind)
}

// probeTar 只读归档的第一个条目头，确认它是完整可读的 tar(.gz)。
func probeTar(p string, kind sourceKind) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r, closeGz, err := tarReader(f, kind, p)
	if err != nil {
		return err
	}
	defer closeGz()
	if _, err := tar.NewReader(r).Next(); err != nil {
		return fmt.Errorf("not a readable tar archive: %w", err)
	}
	return nil
}

// tarReader 按来源形态把文件包成 tar 的输入流；返回的函数负责释放解压器。
func tarReader(f *os.File, kind sourceKind, name string) (io.Reader, func(), error) {
	if kind != sourceTarGzip {
		return f, func() {}, nil
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, func() {}, fmt.Errorf("failed to decompress %s: %w", name, err)
	}
	return gz, func() { _ = gz.Close() }, nil
}

// collectImages 把本架构的 OCI layout 复制到 staging/images，并生成镜像条目。
// BOM 声明的每个引用都必须出现在复制结果里：缺失说明缓存 layout 不全或
// 平台不对，以前只打一行警告就继续出一个缺镜像的"完整包"。
func (o *resolvedPackageOptions) collectImages() ([]artifact.ImageEntry, error) {
	wanted := o.bom.Images()
	if len(wanted) == 0 {
		o.Reporter.Reportf("BOM declares no images; skipping OCI layout")
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(o.ImagesDir, ocilayout.LayoutFile)); err != nil {
		return nil, fmt.Errorf(
			"artifact: OCI layout does not exist: %s (pull the images first, or put the layout in that directory): %w",
			o.ImagesDir, err)
	}
	// 只把 BOM 需要的引用放进归档。缓存 layout 里可能还有其它版本/仓库的镜像，
	// 不过滤会让归档随缓存无限变胖。
	keep := make(map[string]bool, len(wanted))
	for _, img := range wanted {
		keep[img.Reference()] = true
	}
	dst := filepath.Join(o.staging, artifact.DirImages)
	platform := o.OS + "/" + o.Arch
	copied, err := ocilayout.SelectForPlatform(o.ImagesDir, dst, func(ref string) bool {
		return keep[ref]
	}, platform)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, img := range wanted {
		if !slices.Contains(copied, img.Reference()) {
			missing = append(missing, img.Reference())
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf(
			"artifact: OCI layout %s is missing %d of the %s images declared by the BOM: %s; have pack pull them or fill in the layout first",
			o.ImagesDir, len(missing), platform, strings.Join(missing, ", "))
	}
	summary, err := ocilayout.Summary(dst)
	if err != nil {
		return nil, err
	}
	components := imageComponentMap(o.bom)
	entries := make([]artifact.ImageEntry, 0, len(summary))
	for _, s := range summary {
		entries = append(entries, artifact.ImageEntry{
			Component: components[s.Reference],
			Reference: s.Reference,
			Digest:    s.Digest,
			Platform:  s.Platform,
		})
	}
	o.Reporter.Reportf("pruned OCI layout: %d images", len(copied))
	return entries, nil
}

// buildMeta 遍历 staging 生成 meta.json。
func (o *resolvedPackageOptions) buildMeta(placed map[string]placedFile, images []artifact.ImageEntry) (*artifact.Meta, error) {
	meta := &artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       o.bom.Release,
		MaterialKey:   o.materialKey,
		Kubernetes:    o.bom.Kubernetes,
		Arch:          o.Arch,
		OS:            o.OS,
		Created:       o.Created,
		Builder:       Builder,
		Components:    componentEntries(o.bom),
		Images:        images,
	}
	err := filepath.WalkDir(o.staging, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("artifact: %s is not a regular file", p)
		}
		rel, err := filepath.Rel(o.staging, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if artifact.IsReservedPath(rel) {
			return nil
		}
		sum, err := fsutil.SHA256File(p)
		if err != nil {
			return err
		}
		owner := placed[rel]
		if strings.HasPrefix(rel, artifact.DirImages+"/") {
			owner.Category = bom.CategoryImage
		}
		meta.Files = append(meta.Files, artifact.FileEntry{
			Path:      rel,
			SHA256:    sum,
			Size:      info.Size(),
			Mode:      fmt.Sprintf("%04o", info.Mode().Perm()),
			Component: owner.Component,
			Category:  owner.Category,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to walk artifact directory: %w", err)
	}
	meta.Normalize()
	if err := meta.Validate(); err != nil {
		return nil, err
	}
	return meta, nil
}

// componentEntries 列出 meta 所需的 BOM 组件。
func componentEntries(b *bom.BOM) []artifact.ComponentEntry {
	if b == nil {
		return nil
	}
	out := make([]artifact.ComponentEntry, 0, len(b.Components))
	for _, name := range b.Names() {
		c := b.Components[name]
		out = append(out, artifact.ComponentEntry{Name: name, Category: c.Category, Version: c.Version})
	}
	return out
}

// imageComponentMap 把 BOM 镜像引用映射到组件名。
func imageComponentMap(b *bom.BOM) map[string]string {
	out := map[string]string{}
	if b == nil {
		return out
	}
	for _, img := range b.Images() {
		out[img.Reference()] = img.Component
	}
	return out
}

// archiveExtractLimits 是解组件 tar 的总量限制，防止归档炸弹写满硬盘或
// 耗死 CPU。与 artifact 包的解包上限同量级；实际所需通常远低于此。
type archiveExtractLimits struct {
	maxEntries int
	maxBytes   int64
}

var defaultArchiveExtractLimits = archiveExtractLimits{maxEntries: 200_000, maxBytes: 64 << 30}

// extractArchiveMembers 把 tar(.gz) 中所需的成员写入 dstDir，返回 wanted 名到落盘路径的映射。
//
// 成员选择规则（只按 basename 匹配：BOM 只声明可执行文件名，归档内部的目录
// 层级由这里消化）：
//   - 优先取位于 bin/ 目录下的成员（*/bin/<name>）：containerd 归档同时含
//     bin/ctr 与根目录下的其它同名文件时不会拿错；
//   - 没有 bin/ 候选时，同名成员必须恰好一个；同一优先级出现多个候选直接
//     报错并列出，而不是"先到先得"——拿错二进制比打包失败更糟。
func extractArchiveMembers(src string, kind sourceKind, wanted []string, dstDir string) (map[string]string, error) {
	return extractArchiveMembersLimited(src, kind, wanted, dstDir, defaultArchiveExtractLimits)
}

func extractArchiveMembersLimited(src string, kind sourceKind, wanted []string, dstDir string, limits archiveExtractLimits) (map[string]string, error) {
	if limits.maxEntries <= 0 || limits.maxBytes <= 0 {
		return nil, fmt.Errorf("resource limits for extracting archive %s must be positive", src)
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, fmt.Errorf("failed to open archive %s: %w", src, err)
	}
	defer func() { _ = f.Close() }()

	r, closeDec, err := tarReader(f, kind, src)
	if err != nil {
		return nil, err
	}
	defer closeDec()

	scan := &archiveScan{
		src:       src,
		wanted:    wanted,
		dstDir:    dstDir,
		limits:    limits,
		chosen:    make(map[string]archiveCandidate, len(wanted)),
		ambiguous: make(map[string][]string, len(wanted)),
		names:     make([]string, 0, 8),
	}
	if err := scan.scan(tar.NewReader(r)); err != nil {
		return nil, err
	}
	return scan.result()
}

// archiveCandidate 是一个已选中并落盘的归档成员。
type archiveCandidate struct {
	member string // 归档内的路径，只用于错误信息
	path   string // 落盘路径
	rank   int
}

// archiveScan 累加扫描一个组件归档时的候选与资源用量。
type archiveScan struct {
	src        string
	wanted     []string
	dstDir     string
	limits     archiveExtractLimits
	chosen     map[string]archiveCandidate
	ambiguous  map[string][]string
	names      []string
	entries    int
	totalBytes int64
}

func (s *archiveScan) scan(tr *tar.Reader) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("failed to read archive %s: %w", s.src, err)
		}
		if err := s.consider(tr, hdr); err != nil {
			return err
		}
	}
	return nil
}

// consider 检查一个归档条目的资源上限，并按优先级记录/替换候选成员。
func (s *archiveScan) consider(tr *tar.Reader, hdr *tar.Header) error {
	s.entries++
	if s.entries > s.limits.maxEntries {
		return fmt.Errorf("archive %s has more than %d entries (possible archive bomb)", s.src, s.limits.maxEntries)
	}
	if hdr.Size < 0 || hdr.Size > s.limits.maxBytes-s.totalBytes {
		return fmt.Errorf("archive %s expands beyond the %d-byte limit (exceeded at %s; possible archive bomb)",
			s.src, s.limits.maxBytes, hdr.Name)
	}
	s.totalBytes += hdr.Size
	if hdr.Typeflag != tar.TypeReg {
		return nil
	}
	base := path.Base(hdr.Name)
	if len(s.names) < 8 {
		s.names = append(s.names, base)
	}
	if !slices.Contains(s.wanted, base) {
		return nil
	}
	rank := 1
	if path.Base(path.Dir(hdr.Name)) == "bin" {
		rank = 2
	}
	cur, ok := s.chosen[base]
	if ok {
		if rank < cur.rank {
			return nil
		}
		if rank == cur.rank {
			list := s.ambiguous[base]
			if len(list) == 0 {
				list = []string{cur.member}
			}
			s.ambiguous[base] = append(list, hdr.Name)
			return nil
		}
		// 更高优先级的候选替换当前选择：低优先级之间的歧义不再重要。
		delete(s.ambiguous, base)
	}
	dst := filepath.Join(s.dstDir, base)
	mode := fs.FileMode(hdr.Mode).Perm()
	if mode == 0 {
		mode = 0o755
	}
	if err := writeTarMember(dst, mode, tr); err != nil {
		return err
	}
	s.chosen[base] = archiveCandidate{member: hdr.Name, path: dst, rank: rank}
	return nil
}

// result 检查每个 wanted 成员都恰好有一个最高优先级候选。
func (s *archiveScan) result() (map[string]string, error) {
	out := make(map[string]string, len(s.wanted))
	for _, w := range s.wanted {
		c, ok := s.chosen[w]
		if !ok {
			return nil, fmt.Errorf("archive %s does not contain %s (first entries: %s)", s.src, w, strings.Join(s.names, ", "))
		}
		if cands := s.ambiguous[w]; len(cands) > 0 {
			return nil, fmt.Errorf("archive %s has multiple candidates for %s at the same priority (%s); cannot choose one", s.src, w, strings.Join(cands, ", "))
		}
		out[w] = c.path
	}
	return out, nil
}

// writeTarMember 按给定模式把一个 tar 成员写入 dst（fsync + 原子改名）。
func writeTarMember(dst string, mode fs.FileMode, r io.Reader) error {
	return fsutil.WriteStreamingAtomic(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, r)
		return err
	})
}
