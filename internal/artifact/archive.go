package artifact

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// zstdWindowMax 限制解码器内存：生产节点可能只有 2GiB 内存。
const zstdWindowMax = 128 << 20

// ArchiveName 返回一个物料/平台的归档文件名。materialKey 是物料身份
// （见 internal/material）：官方默认物料是物料线 v<k8s>-kp.<n>，站点物料是
// v<k8s>-x-<hash>。images=false 时使用 -lite 后缀（发布方据此区分是否携带镜像）。
func ArchiveName(materialKey, osName, arch string, images bool) string {
	suffix := ""
	if !images {
		suffix = "-lite"
	}
	return fmt.Sprintf("kphase-%s-%s-%s%s.tar.zst", materialKey, osName, arch, suffix)
}

// WriteArchive 把 root 下的物料写成 zstd tar。
// meta.json 必须是第一个条目：load 只解压一遍就能先拿到清单。
// meta 里的 sha256 由调用方预计算；这里在复制时复核大小与哈希。
func WriteArchive(w io.Writer, meta *Meta, root string) error {
	if w == nil {
		return fmt.Errorf("artifact: archive writer is nil")
	}
	if meta == nil {
		return fmt.Errorf("artifact: meta is empty")
	}
	raw, err := MarshalMeta(meta)
	if err != nil {
		return err
	}
	zw, err := zstd.NewWriter(w,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderCRC(true),
		zstd.WithWindowSize(8<<20),
	)
	if err != nil {
		return fmt.Errorf("artifact: failed to initialize zstd writer: %w", err)
	}
	tw := tar.NewWriter(zw)
	fail := func(err error) error {
		_ = tw.Close()
		_ = zw.Close()
		return err
	}
	if err := writeTarEntry(tw, MetaName, 0o644, int64(len(raw)), meta.Created, bytes.NewReader(raw), ""); err != nil {
		return fail(err)
	}
	for _, f := range meta.Files {
		src, err := SafeJoin(root, f.Path)
		if err != nil {
			return fail(err)
		}
		info, err := os.Stat(src)
		if err != nil {
			return fail(fmt.Errorf("artifact: failed to read artifact file %s: %w", f.Path, err))
		}
		if !info.Mode().IsRegular() {
			return fail(fmt.Errorf("artifact: file %s is not a regular file", f.Path))
		}
		if info.Size() != f.Size {
			return fail(fmt.Errorf("artifact: file %s has size %d, but meta records %d", f.Path, info.Size(), f.Size))
		}
		mode, err := f.FileMode()
		if err != nil {
			return fail(err)
		}
		fh, err := os.Open(src)
		if err != nil {
			return fail(fmt.Errorf("artifact: failed to open artifact file %s: %w", f.Path, err))
		}
		err = writeTarEntry(tw, f.Path, mode, f.Size, meta.Created, fh, f.SHA256)
		_ = fh.Close()
		if err != nil {
			return fail(err)
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return fmt.Errorf("artifact: failed to close tar stream: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("artifact: failed to close zstd stream: %w", err)
	}
	return nil
}

// writeTarEntry 写一个普通文件条目，并在复制时复核大小与（可选的）sha256。
func writeTarEntry(tw *tar.Writer, name string, mode fs.FileMode, size int64, mod time.Time, r io.Reader, want string) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     int64(mode.Perm()),
		Size:     size,
		Typeflag: tar.TypeReg,
		ModTime:  mod.UTC(),
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("artifact: failed to write tar header for %s: %w", name, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tw, h), r)
	if err != nil {
		return fmt.Errorf("artifact: failed to write %s: %w", name, err)
	}
	if n != size {
		return fmt.Errorf("artifact: %s wrote %d bytes, but meta records %d", name, n, size)
	}
	if want != "" {
		got := "sha256:" + hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("artifact: content of %s does not match meta (got %s, want %s)", name, got, want)
		}
	}
	return nil
}

// archiveReader 是归档的顺序读取器。
// raw 在开启摘要时是 io.TeeReader(f, hash)：解码器读到的每个压缩字节都会
// 进入哈希，避免为了校验再完整读一遍归档。
type archiveReader struct {
	f    *os.File
	raw  io.Reader
	hash hash.Hash
	zr   *zstd.Decoder
	tr   *tar.Reader
}

func openArchive(path string) (*archiveReader, error) { return openArchiveWithDigest(path, false) }

// openArchiveWithDigest 打开归档；digest=true 时同时计算归档文件的 sha256。
func openArchiveWithDigest(path string, digest bool) (*archiveReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to open archive %s: %w", path, err)
	}
	var (
		raw io.Reader = f
		h   hash.Hash
	)
	if digest {
		h = sha256.New()
		raw = io.TeeReader(f, h)
	}
	zr, err := zstd.NewReader(raw,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(zstdWindowMax),
		zstd.WithDecoderMaxMemory(zstdWindowMax*2),
	)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("artifact: failed to initialize zstd reader: %w", err)
	}
	return &archiveReader{f: f, raw: raw, hash: h, zr: zr, tr: tar.NewReader(zr)}, nil
}

// digest 返回归档文件的 sha256。
// 先抽干 raw：zstd/tar 可能在归档尾部之前停止读取，未读的尾部字节也必须
// 计入摘要，否则"边读边算"得到的值与整文件哈希不一致。
func (a *archiveReader) digest() (string, error) {
	if a == nil || a.hash == nil {
		return "", fmt.Errorf("artifact: archive digest is not enabled")
	}
	if _, err := io.Copy(io.Discard, a.raw); err != nil {
		return "", fmt.Errorf("artifact: failed to read archive digest: %w", err)
	}
	return "sha256:" + hex.EncodeToString(a.hash.Sum(nil)), nil
}

func (a *archiveReader) close() {
	if a == nil {
		return
	}
	if a.zr != nil {
		a.zr.Close()
	}
	if a.f != nil {
		_ = a.f.Close()
	}
}

// readMeta 读取归档的第一个条目，要求它就是 meta.json。
func (a *archiveReader) readMeta() (*Meta, []byte, error) {
	hdr, err := a.tr.Next()
	if err != nil {
		return nil, nil, fmt.Errorf("artifact: failed to read archive (missing %s): %w", MetaName, err)
	}
	if hdr.Name != MetaName {
		return nil, nil, fmt.Errorf("artifact: archive must start with %s, got %q", MetaName, hdr.Name)
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, nil, fmt.Errorf("artifact: %s is not a regular file", MetaName)
	}
	if hdr.Size < 0 || hdr.Size > maxMetaSize {
		return nil, nil, fmt.Errorf("artifact: %s size %d exceeds the limit of %d", MetaName, hdr.Size, maxMetaSize)
	}
	data, err := io.ReadAll(io.LimitReader(a.tr, maxMetaSize+1))
	if err != nil {
		return nil, nil, fmt.Errorf("artifact: failed to read %s: %w", MetaName, err)
	}
	m, err := ParseMeta(data)
	if err != nil {
		return nil, nil, fmt.Errorf("artifact: failed to parse %s: %w", MetaName, err)
	}
	return m, data, nil
}

// ReadMetaFromArchive 只读归档开头的 meta.json，不校验其余内容。
func ReadMetaFromArchive(path string) (*Meta, error) {
	a, err := openArchive(path)
	if err != nil {
		return nil, err
	}
	defer a.close()
	m, _, err := a.readMeta()
	return m, err
}

// InstallOptions 控制一次 load 的落盘行为。
type InstallOptions struct {
	// ExpectedSHA256 是归档的期望摘要（可带或不带 "sha256:" 前缀）。
	// 为空表示不校验归档本身。
	ExpectedSHA256 string
	// Force 为 true 时即使目标目录已经完整也重新解包。
	Force bool
	// Reporter 接收进度行（可选）。
	Reporter Reporter
	// MaxFiles / MaxBytes 限制解包规模；0 表示使用默认上限。
	// 默认值对正常 release 足够宽松，同时挡住"高压缩比 tar.zst 写满磁盘"的
	// 压缩炸弹。
	MaxFiles int
	MaxBytes int64
}

// 解包规模默认上限。
const (
	defaultMaxExtractFiles = 200_000
	defaultMaxExtractBytes = int64(64 << 30) // 64 GiB
)

// extractLimits 把 InstallOptions 的零值解析成默认上限。
type extractLimits struct {
	maxFiles int
	maxBytes int64
}

func (o InstallOptions) limits() extractLimits {
	l := extractLimits{maxFiles: o.MaxFiles, maxBytes: o.MaxBytes}
	if l.maxFiles <= 0 {
		l.maxFiles = defaultMaxExtractFiles
	}
	if l.maxBytes <= 0 {
		l.maxBytes = defaultMaxExtractBytes
	}
	return l
}

// Complete 是物料目录里的完成标记（.complete）。
// Archive 与 SHA256 一起参与幂等判定（见 installedOK）；InstalledAt 仅供排障。
type Complete struct {
	Archive     string    `json:"archive,omitempty"`
	SHA256      string    `json:"sha256"`
	InstalledAt time.Time `json:"installedAt"`
	// MetaSHA256 是 meta.json 的摘要：幂等命中时用来证明目标目录里的清单
	// 仍是解包时那份，而不是被改写/删项后留下的"看似完整"的目录。
	MetaSHA256 string `json:"metaSha256,omitempty"`
}

// Install 把归档解到 destDir，并以目录级原子替换的方式落盘。
// 目标目录已存在且 .complete 记录的是同一份归档（摘要、归档名）、meta 声明的
// 文件都在且大小一致时直接跳过（除非 Force）。最终目录权限固定为 0755。
func Install(ctx context.Context, archivePath, destDir string, opts InstallOptions) (*Meta, error) {
	if strings.TrimSpace(destDir) == "" {
		return nil, fmt.Errorf("artifact: destination directory is empty")
	}
	expected := ""
	if opts.ExpectedSHA256 != "" {
		var err error
		expected, err = NormalizeDigest(opts.ExpectedSHA256)
		if err != nil {
			return nil, err
		}
	}
	// 幂等命中必须基于本次归档的实际摘要：ExpectedSHA256 是调用方的期望值，
	// 不能拿来当已安装归档的摘要，否则同名归档内容被替换时会直接跳过校验。
	digest, err := fsutil.SHA256File(archivePath)
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to compute archive digest: %w", err)
	}
	if expected != "" && !strings.EqualFold(digest, expected) {
		return nil, fmt.Errorf("artifact: archive %s has sha256 %s, want %s (archive is corrupt or has been replaced)", archivePath, digest, expected)
	}
	if !opts.Force {
		if meta, ok := installedOK(destDir, digest, filepath.Base(archivePath)); ok {
			opts.Reporter.Reportf("release %s artifacts are already at %s, skipping extraction (idempotent)", meta.Release, destDir)
			return meta, nil
		}
	}
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, fmt.Errorf("artifact: failed to create parent directory %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(destDir)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to create temporary directory: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmp)
		}
	}()

	opts.Reporter.Reportf("extracting %s → %s", archivePath, destDir)
	meta, actual, err := extractArchive(ctx, archivePath, tmp, opts.Reporter, opts.limits())
	if err != nil {
		return nil, err
	}
	if expected != "" && !strings.EqualFold(actual, expected) {
		return nil, fmt.Errorf("artifact: archive %s has sha256 %s, want %s (archive is corrupt or has been replaced)", archivePath, actual, expected)
	}
	if digest != "" && !strings.EqualFold(actual, digest) {
		return nil, fmt.Errorf("artifact: archive %s changed while being read (%s → %s); retry", archivePath, digest, actual)
	}
	if err := writeCompleteMarker(tmp, archivePath, actual); err != nil {
		return nil, err
	}
	// MkdirTemp 固定给 0700。物料不是秘密，而 bundle list/verify 这类查询命令
	// 不需要 root：目录若是 0700，非 root 的运维在导入后就读不到 meta.json。
	if err := os.Chmod(tmp, 0o755); err != nil {
		return nil, fmt.Errorf("artifact: failed to set artifact directory permissions: %w", err)
	}

	backup, err := installDir(tmp, destDir)
	if err != nil {
		return nil, err
	}
	cleanup = false
	// 两次 rename 之后 fsync 父目录：否则断电后可能只剩 .old 而没有新目录。
	// 文件内容在解包时已逐个 fsync（见 extractArchive），这里只保证目录项落盘。
	if err := fsutil.SyncDir(parent); err != nil {
		return nil, fmt.Errorf("artifact: directory %s was written but fsync of the parent directory failed: %w", destDir, err)
	}
	if backup != "" {
		if err := os.RemoveAll(backup); err != nil {
			opts.Reporter.Reportf("warning: failed to clean up old artifact backup directory %s: %v", backup, err)
		}
		_ = fsutil.SyncDir(parent)
	}
	opts.Reporter.Reportf("imported release %s artifacts into %s (%d files)", meta.Release, destDir, len(meta.Files))
	return meta, nil
}

// writeCompleteMarker 写入 .complete 完成标记（摘要、归档名、安装时间）。
func writeCompleteMarker(tmp, archivePath, digest string) error {
	metaDigest, err := fsutil.SHA256File(filepath.Join(tmp, MetaName))
	if err != nil {
		return fmt.Errorf("artifact: failed to compute meta.json digest: %w", err)
	}
	complete := Complete{Archive: filepath.Base(archivePath), SHA256: digest, InstalledAt: time.Now().UTC(), MetaSHA256: metaDigest}
	data, err := jsonx.MarshalIndent(complete)
	if err != nil {
		return fmt.Errorf("artifact: failed to serialize completion marker: %w", err)
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(tmp, CompleteName), append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("artifact: failed to write completion marker: %w", err)
	}
	return nil
}

// installDir 用临时目录替换目标目录，旧的先改名成 .old 作为回滚备份。
// 返回的 backup 非空时由调用方负责清理；rename 失败时尝试恢复旧目录。
func installDir(tmp, destDir string) (string, error) {
	backup := ""
	if _, err := os.Stat(destDir); err == nil {
		backup = destDir + ".old"
		if err := os.RemoveAll(backup); err != nil {
			return "", fmt.Errorf("artifact: failed to clean up old backup directory %s: %w", backup, err)
		}
		if err := os.Rename(destDir, backup); err != nil {
			return "", fmt.Errorf("artifact: failed to back up old artifact directory %s: %w", destDir, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("artifact: failed to check target directory %s: %w", destDir, err)
	}
	if err := os.Rename(tmp, destDir); err != nil {
		errs := []error{fmt.Errorf("artifact: failed to install artifacts into %s: %w", destDir, err)}
		if backup != "" {
			// 回滚失败时旧物料仍完整地留在 .old；把它说清楚，而不是让 operator
			// 面对一个"物料目录消失"的节点。
			if rbErr := os.Rename(backup, destDir); rbErr != nil {
				errs = append(errs, fmt.Errorf(
					"artifact: failed to restore the old bundle (the original bundle is still intact in %s; move it back to %s manually): %w", backup, destDir, rbErr))
			}
		}
		return "", errors.Join(errs...)
	}
	return backup, nil
}

// installedOK 报告 destDir 是否已经完整安装了同一份归档。
// 三道检查：.complete 的摘要与归档名都要对得上、meta.json 可解析、
// meta 声明的每个文件都在且大小一致（不解哈希：那是 bundle verify 的工作，
// 但"目录被删了一半"这种损坏不能被幂等判定跳过）。
func installedOK(destDir, digest, archiveBase string) (*Meta, bool) {
	data, err := os.ReadFile(filepath.Join(destDir, CompleteName))
	if err != nil {
		return nil, false
	}
	var c Complete
	if err := jsonx.Unmarshal(data, &c); err != nil {
		return nil, false
	}
	if !strings.EqualFold(c.SHA256, digest) {
		return nil, false
	}
	// .complete 必须记录归档名：同一份内容换个文件名导入会重新解包，不能靠
	// 缺失字段的旧标记跳过检查。
	if c.Archive == "" || c.Archive != archiveBase {
		return nil, false
	}
	// meta.json 被改写（删掉条目、改大小/哈希）后不能再用旧标记跳过解包。
	metaDigest, err := fsutil.SHA256File(filepath.Join(destDir, MetaName))
	if err != nil || c.MetaSHA256 == "" || !strings.EqualFold(c.MetaSHA256, metaDigest) {
		return nil, false
	}
	meta, err := LoadMeta(destDir)
	if err != nil {
		return nil, false
	}
	for _, f := range meta.Files {
		abs, err := SafeJoin(destDir, f.Path)
		if err != nil {
			return nil, false
		}
		info, err := os.Lstat(abs)
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
			return nil, false
		}
	}
	return meta, true
}

// checkExtractLimits 在写盘前挡住超大的 meta。
// 用逐项累加而不是 Meta.TotalSize，既避免 int64 溢出，也能给出准确的超限项。
func checkExtractLimits(meta *Meta, limits extractLimits) error {
	if len(meta.Files) > limits.maxFiles {
		return fmt.Errorf("artifact: archive contains %d files, exceeding the limit of %d", len(meta.Files), limits.maxFiles)
	}
	var total int64
	for _, f := range meta.Files {
		if f.Size > limits.maxBytes-total {
			return fmt.Errorf("artifact: archive expands beyond the %d-byte limit (exceeded at %s)", limits.maxBytes, f.Path)
		}
		total += f.Size
	}
	return nil
}

// extractArchive 单遍解压：先读 meta.json，再逐个校验并写出文件。
func extractArchive(ctx context.Context, archivePath, destDir string, reporter Reporter, limits extractLimits) (*Meta, string, error) {
	a, err := openArchiveWithDigest(archivePath, true)
	if err != nil {
		return nil, "", err
	}
	defer a.close()
	meta, raw, err := a.readMeta()
	if err != nil {
		return nil, "", err
	}
	if err := checkExtractLimits(meta, limits); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, "", fmt.Errorf("artifact: failed to create directory %s: %w", destDir, err)
	}
	if err := os.WriteFile(filepath.Join(destDir, MetaName), raw, 0o644); err != nil {
		return nil, "", fmt.Errorf("artifact: failed to write %s: %w", MetaName, err)
	}
	seen := map[string]bool{MetaName: true}
	written := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		hdr, err := a.tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("artifact: failed to read archive: %w", err)
		}
		entry, err := checkArchiveEntry(hdr, meta, seen)
		if err != nil {
			return nil, "", err
		}
		if err := writeExtractedEntry(destDir, entry, a.tr); err != nil {
			return nil, "", err
		}
		seen[entry.Path] = true
		written++
	}
	if err := missingFiles(meta, seen); err != nil {
		return nil, "", err
	}
	digest, err := a.digest()
	if err != nil {
		return nil, "", err
	}
	reporter.Reportf("extracted %d files", written)
	return meta, digest, nil
}

// writeExtractedEntry 解压并校验一个归档条目：先 fsync 再改写权限，
// 保证断电后 .complete 不会先于文件内容落盘。
func writeExtractedEntry(destDir string, entry FileEntry, tr io.Reader) error {
	dst, err := SafeJoin(destDir, entry.Path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("artifact: failed to create directory %s: %w", filepath.Dir(dst), err)
	}
	mode, _ := entry.FileMode()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("artifact: failed to create %s: %w", entry.Path, err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), tr)
	if copyErr == nil {
		// 先 fsync 再写 .complete：否则断电后可能出现"完成标记已落盘、
		// 文件内容还在页缓存"，之后 Install 的幂等判定会跳过修复。
		copyErr = f.Sync()
	}
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("artifact: failed to write %s: %w", entry.Path, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("artifact: failed to close %s: %w", entry.Path, closeErr)
	}
	if n != entry.Size {
		return fmt.Errorf("artifact: %s has %d bytes, but meta records %d", entry.Path, n, entry.Size)
	}
	if entry.SHA256 != "" {
		got := "sha256:" + hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, entry.SHA256) {
			return fmt.Errorf("artifact: content of %s does not match meta (got %s, want %s)", entry.Path, got, entry.SHA256)
		}
	}
	if err := os.Chmod(dst, mode.Perm()); err != nil {
		return fmt.Errorf("artifact: failed to set permissions on %s: %w", entry.Path, err)
	}
	return nil
}

// structuralEntryError 校验归档条目的结构规则（普通文件/路径/保留名/重复）。
// VerifyArchive 与解包共用这一份，避免两侧的安全规则各自漂移。
func structuralEntryError(hdr *tar.Header, seen map[string]bool) error {
	if hdr.Typeflag != tar.TypeReg {
		return fmt.Errorf("artifact: archive entry %q is not a regular file (type=%d)", hdr.Name, hdr.Typeflag)
	}
	if err := ValidateBundlePath(hdr.Name); err != nil {
		return fmt.Errorf("artifact: invalid archive entry %q: %w", hdr.Name, err)
	}
	if IsReservedPath(hdr.Name) {
		return fmt.Errorf("artifact: archive entry %q is reserved by the format", hdr.Name)
	}
	if seen[hdr.Name] {
		return fmt.Errorf("artifact: duplicate archive entry %q", hdr.Name)
	}
	return nil
}

// checkArchiveEntry 校验一个 tar 条目并返回它对应的 meta 记录。
func checkArchiveEntry(hdr *tar.Header, meta *Meta, seen map[string]bool) (FileEntry, error) {
	if err := structuralEntryError(hdr, seen); err != nil {
		return FileEntry{}, err
	}
	entry, ok := meta.Find(hdr.Name)
	if !ok {
		return FileEntry{}, fmt.Errorf("artifact: archive entry %q is not listed in meta.json", hdr.Name)
	}
	if hdr.Size != entry.Size {
		return FileEntry{}, fmt.Errorf("artifact: %s has tar size %d, but meta records %d", hdr.Name, hdr.Size, entry.Size)
	}
	wantMode, err := entry.FileMode()
	if err != nil {
		return FileEntry{}, err
	}
	if got := fs.FileMode(hdr.Mode).Perm(); got != wantMode.Perm() {
		return FileEntry{}, fmt.Errorf("artifact: %s has tar permissions %04o, but meta records %04o", hdr.Name, got, wantMode.Perm())
	}
	return entry, nil
}

func missingFiles(meta *Meta, seen map[string]bool) error {
	var missing []string
	for _, f := range meta.Files {
		if !seen[f.Path] {
			missing = append(missing, f.Path)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("artifact: archive is missing %d files declared in meta: %s", len(missing), strings.Join(missing, ", "))
	}
	return nil
}
