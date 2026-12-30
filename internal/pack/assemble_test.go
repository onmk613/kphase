package pack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

const assembleTestBOM = `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  kubelet:
    version: v1.37.1
    category: k8s
    binaries: [kubelet]
    source: https://example.invalid/kubelet-{arch}
`

const assembleTestBOMWithImage = `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  kubelet:
    version: v1.37.1
    category: k8s
    binaries: [kubelet]
    source: https://example.invalid/kubelet-{arch}
    image: registry.k8s.io/pause:3.10.2
`

// fakeELF 生成一个只带文件头的 64 位小端 ELF（62=amd64，183=arm64）。
// pack 现在要求物料里的每个二进制都是目标平台的可执行文件，缓存里不能再放
// shell 脚本冒充。
func assembleFakeELF(machine uint16, marker string) []byte {
	b := make([]byte, 64)
	copy(b, "\x7fELF")
	b[4] = 2 // ELFCLASS64
	b[5] = 1 // ELFDATA2LSB
	b[18] = byte(machine)
	b[19] = byte(machine >> 8)
	copy(b[24:], marker)
	return b
}

func seedKubeletCache(t *testing.T, b *bom.BOM, cache, content string) string {
	t.Helper()
	return seedCache(t, b, cache, []byte(content))
}

// seedCache 把一份内容写到测试 BOM 的 kubelet 缓存路径上。
func seedCache(t *testing.T, b *bom.BOM, cache string, content []byte) string {
	t.Helper()
	src, err := b.SourceURL("kubelet", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	cachePath, err := CachePathForSource(cache, "kubelet", b.Components["kubelet"].Version, "amd64", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, content, 0o755); err != nil {
		t.Fatal(err)
	}
	return cachePath
}

func TestPackageProducesArchive(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))
	out := t.TempDir()
	res, err := Package(context.Background(), PackageOptions{
		BOM:       b,
		CacheRoot: cache,
		OutDir:    out,
		Arch:      "amd64",
		OS:        "linux",
		Created:   time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	if filepath.Base(res.Archive) != artifact.ArchiveName(wantMaterialKey(t, b, "linux", "amd64"), "linux", "amd64", false) {
		t.Fatalf("archive name = %s", res.Archive)
	}
	if _, err := os.Stat(res.Archive + ".sha256"); err != nil {
		t.Fatalf("sidecar: %v", err)
	}
	meta, err := artifact.ReadMetaFromArchive(res.Archive)
	if err != nil {
		t.Fatalf("ReadMetaFromArchive: %v", err)
	}
	if meta.Release != b.Release || meta.Arch != "amd64" || meta.OS != "linux" {
		t.Fatalf("meta = %+v", meta)
	}
	if meta.FormatVersion != artifact.FormatVersion || meta.Builder != Builder {
		t.Fatalf("meta formatVersion/builder = %d/%q", meta.FormatVersion, meta.Builder)
	}
	if len(meta.Files) != 1 {
		t.Fatalf("files = %d, want 1（归档不应包含 kphase）", len(meta.Files))
	}
	if _, ok := meta.Find("bin/k8s/kubelet"); !ok {
		t.Fatalf("kubelet missing: %+v", meta.Files)
	}

	dest := filepath.Join(t.TempDir(), "material")
	if _, err := artifact.Install(context.Background(), res.Archive, dest, artifact.InstallOptions{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	report, err := artifact.VerifyDir(dest, artifact.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyDir: %v", err)
	}
	if !report.OK() {
		t.Fatalf("VerifyDir: %v", report.Error())
	}
}

// TestPackageStagingLeavesOutDirClean 锁定暂存目录建在 OutDir 且打包后被清掉：
// 输出目录里只能有归档与 .sha256。
func TestPackageStagingLeavesOutDirClean(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))
	out := t.TempDir()
	if _, err := Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: cache, OutDir: out, Arch: "amd64", OS: "linux",
	}); err != nil {
		t.Fatalf("Package: %v", err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("输出目录条目 = %v，期望只有归档与 .sha256", names)
	}
}

// TestPackageRejectsNonExecutableCache：缓存里不是目标平台可执行文件（这里是脚本）
// 且没有下载器时必须失败，不能把脚本当 kubelet 打进包。
func TestPackageRejectsNonExecutableCache(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, "#!/bin/sh\necho kubelet\n")
	_, err = Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: cache, OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
	})
	if !errors.Is(err, ErrMaterialMissing) {
		t.Fatalf("err = %v，期望 ErrMaterialMissing（缓存不可用且无下载器）", err)
	}
}

// TestPackageRejectsWrongArchCache：arm64 的缓存不能当 amd64 用。
func TestPackageRejectsWrongArchCache(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(183, "arm64")))
	_, err = Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: cache, OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
	})
	if err == nil || !strings.Contains(err.Error(), "arm64") {
		t.Fatalf("err = %v，期望指出缓存是 arm64 可执行文件", err)
	}
}

// TestPackageRedownloadsCorruptCache 守住"缓存命中也校验"：缓存是半截/非可执行
// 文件时，视为未命中重新下载，并使用下载到的内容。
func TestPackageRedownloadsCorruptCache(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	cachePath := seedKubeletCache(t, b, cache, "<html>mirror error page</html>")
	fresh := assembleFakeELF(62, "fresh")
	res, err := Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: cache, OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
		Downloader: staticDownloader{body: fresh},
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	entry, ok := res.Meta.Find("bin/k8s/kubelet")
	if !ok {
		t.Fatalf("kubelet missing: %+v", res.Meta.Files)
	}
	if want := fsutil.SHA256Bytes(fresh); entry.SHA256 != want {
		t.Fatalf("kubelet sha256 = %s，期望 %s（说明损坏缓存没有被重新下载）", entry.SHA256, want)
	}
	if got, err := os.ReadFile(cachePath); err != nil || !bytes.Equal(got, fresh) {
		t.Fatalf("缓存内容 = %q, err=%v，期望重新下载的内容", got, err)
	}
}

// TestPackageRejectsBadDownload：下载到的是错误页/空内容也必须立刻失败，
// 而不是解包时才报"没有这个成员"。
func TestPackageRejectsBadDownload(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: t.TempDir(), OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
		Downloader: staticDownloader{body: []byte("<html>404</html>")},
	})
	if err == nil || !strings.Contains(err.Error(), "is unusable") {
		t.Fatalf("err = %v，期望下载后校验失败", err)
	}
	// 空文件同样不行。
	_, err = Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: t.TempDir(), OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
		Downloader: staticDownloader{body: nil},
	})
	if err == nil || !strings.Contains(err.Error(), "is unusable") {
		t.Fatalf("err = %v，期望空下载被拒绝", err)
	}
}

// TestPackageExtractsArchivePreferringBin：归档来源按 */bin/<name> 优先提取，
// 并且放进物料的二进制仍要通过 CheckExecutable。
func TestPackageExtractsArchivePreferringBin(t *testing.T) {
	const archiveBOM = `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  runtime-x:
    version: v1.2.3
    category: runtime
    binaries: [tool]
    source: https://example.invalid/tool-{arch}.tar.gz
`
	b, err := bom.Parse([]byte(archiveBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	src, err := b.SourceURL("runtime-x", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(src); got != "tool-amd64.tar.gz" {
		t.Fatalf("source basename = %s", got)
	}
	cachePath, err := CachePathForSource(cache, "runtime-x", "v1.2.3", "amd64", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	// 根目录下的 tool 是脚本（错的），bin/tool 才是真正的可执行文件。
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeMember(t, tw, "./tool", []byte("#!/bin/sh\necho decoy\n"), 0o755)
	writeMember(t, tw, "bin/tool", assembleFakeELF(62, "real"), 0o755)
	writeMember(t, tw, "README.md", []byte("doc"), 0o644)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: cache, OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	entry, ok := res.Meta.Find("bin/runtime/tool")
	if !ok {
		t.Fatalf("tool missing: %+v", res.Meta.Files)
	}
	if want := fsutil.SHA256Bytes(assembleFakeELF(62, "real")); entry.SHA256 != want {
		t.Fatalf("tool sha256 = %s，期望 bin/tool 的 %s（说明拿了根目录下的同名文件）", entry.SHA256, want)
	}
}

func writeMember(t *testing.T, tw *tar.Writer, name string, body []byte, mode int64) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
}

// TestPackageRejectsAmbiguousArchiveMember：同一优先级有多个同名成员时必须报错，
// 不能"先到先得"。
func TestPackageRejectsAmbiguousArchiveMember(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeMember(t, tw, "a/tool", assembleFakeELF(62, "a"), 0o755)
	writeMember(t, tw, "b/tool", assembleFakeELF(62, "b"), 0o755)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "tool.tar")
	if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := extractArchiveMembers(src, sourceTar, []string{"tool"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "multiple candidates") {
		t.Fatalf("err = %v，期望歧义报错", err)
	}
}

// TestExtractArchiveMembersEnforcesLimits 固定 P2-10：组件 tar 必须有
// 条目数与解压总量上限；恶意来源不能通过压缩比/海量条目写满 staging。
func TestExtractArchiveMembersEnforcesLimits(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeMember(t, tw, "a/tool", []byte("abcde"), 0o755)
	writeMember(t, tw, "b/extra", []byte("fghij"), 0o755)
	writeMember(t, tw, "c/extra", []byte("klmno"), 0o755)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "tool.tar")
	if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := extractArchiveMembersLimited(src, sourceTar, []string{"tool"}, t.TempDir(),
		archiveExtractLimits{maxEntries: 2, maxBytes: 100}); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Fatalf("条目数超限必须报错，got %v", err)
	}
	if _, err := extractArchiveMembersLimited(src, sourceTar, []string{"tool"}, t.TempDir(),
		archiveExtractLimits{maxEntries: 100, maxBytes: 10}); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("解压总量超限必须报错，got %v", err)
	}
	if _, err := extractArchiveMembersLimited(src, sourceTar, []string{"tool"}, t.TempDir(),
		archiveExtractLimits{maxEntries: 3, maxBytes: 15}); err != nil {
		t.Fatalf("刚好在上限内应允许：%v", err)
	}
}

// TestClassifySource 锁定归档格式的识别与明确拒绝。
func TestClassifySource(t *testing.T) {
	cases := map[string]sourceKind{
		"https://x/y.tar.gz": sourceTarGzip,
		"https://x/y.TGZ":    sourceTarGzip,
		"https://x/y.tar":    sourceTar,
		"https://x/kubelet":  sourceSingle,
		"https://x/y.gz":     sourceSingle,
	}
	for in, want := range cases {
		got, err := classifySource(in)
		if err != nil || got != want {
			t.Errorf("classifySource(%q) = %v, %v；期望 %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"https://x/y.tar.xz", "https://x/y.tar.zst", "https://x/y.zip", "https://x/y.tar.bz2"} {
		if _, err := classifySource(bad); err == nil {
			t.Errorf("classifySource(%q) 应拒绝不支持的归档格式", bad)
		}
	}
}

// TestPackageRejectsUnsupportedArchiveFormat：.tar.xz 的 source 不能被当成单文件打包。
func TestPackageRejectsUnsupportedArchiveFormat(t *testing.T) {
	const xzBOM = `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  weird:
    version: v1.0.0
    category: runtime
    binaries: [weirdd]
    source: https://example.invalid/weird-{arch}.tar.xz
`
	b, err := bom.Parse([]byte(xzBOM))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Package(context.Background(), PackageOptions{
		BOM: b, CacheRoot: t.TempDir(), OutDir: t.TempDir(), Arch: "amd64", OS: "linux",
		Downloader: staticDownloader{body: assembleFakeELF(62, "weird")},
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported archive format") {
		t.Fatalf("err = %v，期望明确拒绝 .tar.xz", err)
	}
}

// TestPackageDefaultsToAMD64：库层不传 Arch 时默认 amd64（与 CLI 一致），并在注释里写明。
func TestPackageDefaultsToAMD64(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))
	res, err := Package(context.Background(), PackageOptions{BOM: b, CacheRoot: cache, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	if res.Meta.Arch != DefaultArch || res.Meta.OS != DefaultOS || DefaultArch != "amd64" {
		t.Fatalf("默认平台 = %s/%s，期望 linux/amd64", res.Meta.OS, res.Meta.Arch)
	}
}

// TestPackageFiltersImagesToBOM 确认缓存 layout 里多余的镜像不会进归档。
func TestPackageFiltersImagesToBOM(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOMWithImage))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))

	layoutDir := t.TempDir()
	lp, err := layout.Write(layoutDir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	want := b.Images()[0].Reference()
	for _, ref := range []string{want, "registry.k8s.io/pause:3.9.0"} {
		opts := []layout.Option{
			layout.WithAnnotations(map[string]string{ocilayout.RefNameAnnotation: ref}),
			layout.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}),
		}
		if err := lp.AppendImage(empty.Image, opts...); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Package(context.Background(), PackageOptions{
		BOM:           b,
		CacheRoot:     cache,
		OutDir:        t.TempDir(),
		Arch:          "amd64",
		OS:            "linux",
		IncludeImages: true,
		ImagesDir:     layoutDir,
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	if len(res.Meta.Images) != 1 {
		t.Fatalf("镜像数 = %d，期望 1：%+v", len(res.Meta.Images), res.Meta.Images)
	}
	if res.Meta.Images[0].Reference != want {
		t.Fatalf("镜像 = %s，期望 %s", res.Meta.Images[0].Reference, want)
	}
}

// TestPackageFailsWhenBOMImageMissingFromLayout：BOM 声明的镜像不在缓存 layout
// （或只有别的平台）时必须报错并列出，不能出一个缺镜像的"完整包"。
func TestPackageFailsWhenBOMImageMissingFromLayout(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOMWithImage))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))
	layoutDir := t.TempDir()
	lp, err := layout.Write(layoutDir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	// 只有 arm64 平台的 pause：对本架构的打包来说等于缺失。
	opts := []layout.Option{
		layout.WithAnnotations(map[string]string{ocilayout.RefNameAnnotation: b.Images()[0].Reference()}),
		layout.WithPlatform(v1.Platform{OS: "linux", Architecture: "arm64"}),
	}
	if err := lp.AppendImage(empty.Image, opts...); err != nil {
		t.Fatal(err)
	}
	_, err = Package(context.Background(), PackageOptions{
		BOM:           b,
		CacheRoot:     cache,
		OutDir:        t.TempDir(),
		Arch:          "amd64",
		OS:            "linux",
		IncludeImages: true,
		ImagesDir:     layoutDir,
	})
	if err == nil || !strings.Contains(err.Error(), "is missing 1 of the linux/amd64 images") {
		t.Fatalf("err = %v，期望列出缺失的镜像", err)
	}
}

// TestPackageFiltersImagesWithImageOverride 确认生效 BOM 的按组件镜像覆盖
// 和缓存 layout 里的引用一致时，镜像不会被过滤掉。
func TestPackageFiltersImagesWithImageOverride(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOMWithImage))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "kubelet")))

	effective, err := b.WithImageOverrides(map[string]string{
		"kubelet": "registry.example.com/mirror/pause:3.10.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	layoutDir := t.TempDir()
	lp, err := layout.Write(layoutDir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	want := effective.Images()[0].Reference()
	for _, ref := range []string{want, b.Images()[0].Reference()} {
		opts := []layout.Option{
			layout.WithAnnotations(map[string]string{ocilayout.RefNameAnnotation: ref}),
			layout.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"}),
		}
		if err := lp.AppendImage(empty.Image, opts...); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Package(context.Background(), PackageOptions{
		BOM:           effective,
		CacheRoot:     cache,
		OutDir:        t.TempDir(),
		Arch:          "amd64",
		OS:            "linux",
		IncludeImages: true,
		ImagesDir:     layoutDir,
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	if len(res.Meta.Images) != 1 || res.Meta.Images[0].Reference != want {
		t.Fatalf("镜像 = %+v，期望只保留 %s", res.Meta.Images, want)
	}
}

// staticDownloader 用固定内容模拟组件下载。
type staticDownloader struct {
	body []byte
}

func (d staticDownloader) Download(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(d.body)), nil
}

// TestPackageRefreshReplacesComponentCache 守住 --refresh：即使缓存文件存在，
// 也必须重新下载并让归档使用新内容。
func TestPackageRefreshReplacesComponentCache(t *testing.T) {
	b, err := bom.Parse([]byte(assembleTestBOM))
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	cachePath := seedKubeletCache(t, b, cache, string(assembleFakeELF(62, "old-kubelet")))
	fresh := assembleFakeELF(62, "new-kubelet")

	res, err := Package(context.Background(), PackageOptions{
		BOM:        b,
		CacheRoot:  cache,
		OutDir:     t.TempDir(),
		Arch:       "amd64",
		OS:         "linux",
		Refresh:    true,
		Downloader: staticDownloader{body: fresh},
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	entry, ok := res.Meta.Find("bin/k8s/kubelet")
	if !ok {
		t.Fatalf("kubelet missing: %+v", res.Meta.Files)
	}
	if want := fsutil.SHA256Bytes(fresh); entry.SHA256 != want {
		t.Fatalf("kubelet sha256 = %s，期望 %s（说明 --refresh 没有重新下载）", entry.SHA256, want)
	}
	got, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, fresh) {
		t.Fatalf("缓存内容 = %q，期望重新下载的内容", got)
	}
}

const sharedSourceBOM = `release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  kubelet:
    version: v1.37.1
    category: k8s
    binaries: [kubelet]
    source: https://example.invalid/kubernetes-server-{arch}.tar.gz
  kubectl:
    version: v1.37.1
    category: k8s
    binaries: [kubectl]
    source: https://example.invalid/kubernetes-server-{arch}.tar.gz
`

type countingDownloader struct {
	body  []byte
	calls int
}

func (d *countingDownloader) Download(context.Context, string) (io.ReadCloser, error) {
	d.calls++
	return io.NopCloser(bytes.NewReader(d.body)), nil
}

// TestPackageDownloadsSharedSourceOnce：多个组件指向同一个 server tarball 时
// 只下载一次、只解压一次，并分别把二进制放进各自的物料路径。
func TestPackageDownloadsSharedSourceOnce(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeMember(t, tw, "kubernetes/server/bin/kubelet", assembleFakeELF(62, "kubelet"), 0o755)
	writeMember(t, tw, "kubernetes/server/bin/kubectl", assembleFakeELF(62, "kubectl"), 0o755)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	b, err := bom.Parse([]byte(sharedSourceBOM))
	if err != nil {
		t.Fatal(err)
	}
	dl := &countingDownloader{body: buf.Bytes()}
	res, err := Package(context.Background(), PackageOptions{
		BOM:        b,
		CacheRoot:  t.TempDir(),
		OutDir:     t.TempDir(),
		Arch:       "amd64",
		OS:         "linux",
		Downloader: dl,
	})
	if err != nil {
		t.Fatalf("Package: %v", err)
	}
	if dl.calls != 1 {
		t.Fatalf("共享来源下载次数 = %d, want 1", dl.calls)
	}
	got := map[string]bool{}
	for _, f := range res.Meta.Files {
		got[f.Path] = true
	}
	for _, want := range []string{"bin/k8s/kubelet", "bin/k8s/kubectl"} {
		if !got[want] {
			t.Errorf("物料缺少 %s：%v", want, got)
		}
	}
}

// wantMaterialKey 返回测试 BOM 的物料身份 key（站点物料：测试 BOM 与内嵌默认不同）。
func wantMaterialKey(t *testing.T, b *bom.BOM, osName, arch string) string {
	t.Helper()
	key, err := material.Key(b, osName, arch)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
