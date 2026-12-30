package artifact

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// VerifyOptions 控制齐备性检查的深度。零值表示“能查的都查”。
type VerifyOptions struct {
	// NoHash 跳过逐文件 sha256（只查存在、大小、权限、架构）。
	NoHash bool
	// NoArch 跳过 ELF/Mach-O 架构检查。
	NoArch bool
}

// HashMismatch 描述一个内容与 meta 不一致的文件。
type HashMismatch struct {
	Path string `json:"path"`
	Want string `json:"want"`
	Got  string `json:"got"`
}

// SizeMismatch 描述一个大小与 meta 不一致的文件。
type SizeMismatch struct {
	Path string `json:"path"`
	Want int64  `json:"want"`
	Got  int64  `json:"got"`
}

// ModeMismatch 描述一个权限与 meta 不一致的文件。
type ModeMismatch struct {
	Path string      `json:"path"`
	Want fs.FileMode `json:"-"`
	Got  fs.FileMode `json:"-"`
}

// String 渲染权限不匹配。
func (m ModeMismatch) String() string {
	return fmt.Sprintf("%s has permissions %04o, but meta records %04o", m.Path, m.Got.Perm(), m.Want.Perm())
}

// Report 是一次齐备性检查的结果。
type Report struct {
	Source         string         `json:"source"`
	Release        string         `json:"release"`
	OS             string         `json:"os"`
	Arch           string         `json:"arch"`
	FilesChecked   int            `json:"filesChecked"`
	Missing        []string       `json:"missing,omitempty"`
	Unknown        []string       `json:"unknown,omitempty"`
	HashMismatches []HashMismatch `json:"hashMismatches,omitempty"`
	SizeMismatches []SizeMismatch `json:"sizeMismatches,omitempty"`
	ModeMismatches []ModeMismatch `json:"modeMismatches,omitempty"`
	ArchMismatches []string       `json:"archMismatches,omitempty"`
	// ImageMismatches 列出 meta.Images 声明但 OCI layout 里缺失的镜像引用。
	ImageMismatches []string `json:"imageMismatches,omitempty"`
}

// OK 报告是否通过全部检查。
func (r *Report) OK() bool {
	if r == nil {
		return false
	}
	return len(r.Missing) == 0 && len(r.Unknown) == 0 &&
		len(r.HashMismatches) == 0 && len(r.SizeMismatches) == 0 &&
		len(r.ModeMismatches) == 0 && len(r.ArchMismatches) == 0 &&
		len(r.ImageMismatches) == 0
}

// Issue 是一类校验问题及其数量；Long/Short 分别是错误信息与命令行摘要的措辞。
type Issue struct {
	Long  string
	Short string
	Count int
}

// Issues 按固定顺序返回非空的问题分类：错误信息与命令行摘要共用这一份统计。
func (r *Report) Issues() []Issue {
	if r == nil {
		return nil
	}
	var out []Issue
	for _, issue := range []Issue{
		{Long: "files missing", Short: "missing", Count: len(r.Missing)},
		{Long: "files not listed in meta", Short: "extra", Count: len(r.Unknown)},
		{Long: "file hash mismatches", Short: "hash mismatch", Count: len(r.HashMismatches)},
		{Long: "file size mismatches", Short: "size mismatch", Count: len(r.SizeMismatches)},
		{Long: "file permission mismatches", Short: "permission mismatch", Count: len(r.ModeMismatches)},
		{Long: "file architecture mismatches", Short: "architecture mismatch", Count: len(r.ArchMismatches)},
		{Long: "declared images missing from the OCI layout", Short: "image missing", Count: len(r.ImageMismatches)},
	} {
		if issue.Count > 0 {
			out = append(out, issue)
		}
	}
	return out
}

// Error 把校验结果汇总为 error。
func (r *Report) Error() error {
	if r == nil {
		return fmt.Errorf("artifact: verification report is empty")
	}
	if r.OK() {
		return nil
	}
	parts := make([]string, 0, 6)
	for _, issue := range r.Issues() {
		parts = append(parts, fmt.Sprintf("%d %s", issue.Count, issue.Long))
	}
	return fmt.Errorf("artifact: verification failed for %s: %s", r.Source, strings.Join(parts, "; "))
}

// VerifyDir 校验一个已落盘的物料目录。
func VerifyDir(dir string, opts VerifyOptions) (*Report, error) {
	meta, err := LoadMeta(dir)
	if err != nil {
		return nil, err
	}
	report := &Report{
		Source:  dir,
		Release: meta.Release,
		OS:      meta.OS,
		Arch:    meta.Arch,
	}
	seen := make(map[string]bool, len(meta.Files))
	for _, f := range meta.Files {
		seen[f.Path] = true
	}
	for _, f := range meta.Files {
		if err := verifyDirEntry(dir, f, meta, opts, report); err != nil {
			return nil, err
		}
	}
	if err := walkMaterial(dir, func(rel string, _ fs.FileInfo) {
		if seen[rel] {
			return
		}
		if rel == MetaName || rel == CompleteName {
			return
		}
		report.Unknown = append(report.Unknown, rel)
	}); err != nil {
		return nil, err
	}
	layoutDir := filepath.Join(dir, DirImages)
	if _, err := os.Stat(filepath.Join(layoutDir, ocilayout.LayoutFile)); err == nil {
		refs, err := ocilayout.References(layoutDir)
		if err != nil {
			report.Unknown = append(report.Unknown, DirImages+"/: "+err.Error())
		} else if len(meta.Images) > 0 {
			// meta 声明的镜像必须在 OCI layout 里真实存在：index 丢引用或
			// images/ 被裁剪后 verify 仍要通过，问题会拖到节点上 LoadImages 才暴露。
			have := make(map[string]bool, len(refs))
			for _, ref := range refs {
				have[ref] = true
			}
			for _, img := range meta.Images {
				if !have[img.Reference] {
					report.ImageMismatches = append(report.ImageMismatches, img.Reference)
				}
			}
		}
	} else if len(meta.Images) > 0 {
		for _, img := range meta.Images {
			report.ImageMismatches = append(report.ImageMismatches, img.Reference)
		}
	}
	sortStrings(report.Missing)
	sortStrings(report.Unknown)
	sortStrings(report.ImageMismatches)
	return report, nil
}

// verifyDirEntry 校验物料目录里的一个 meta 条目，并把问题记入 report。
func verifyDirEntry(dir string, f FileEntry, meta *Meta, opts VerifyOptions, report *Report) error {
	abs, err := SafeJoin(dir, f.Path)
	if err != nil {
		report.Unknown = append(report.Unknown, f.Path)
		return nil
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			report.Missing = append(report.Missing, f.Path)
			return nil
		}
		return fmt.Errorf("artifact: failed to read %s: %w", f.Path, err)
	}
	if !info.Mode().IsRegular() {
		report.Unknown = append(report.Unknown, f.Path)
		return nil
	}
	if info.Size() != f.Size {
		report.SizeMismatches = append(report.SizeMismatches, SizeMismatch{Path: f.Path, Want: f.Size, Got: info.Size()})
	}
	mode, err := f.FileMode()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != mode.Perm() {
		report.ModeMismatches = append(report.ModeMismatches, ModeMismatch{Path: f.Path, Want: mode, Got: info.Mode()})
	}
	if !opts.NoHash && f.SHA256 != "" {
		got, err := fsutil.SHA256File(abs)
		if err != nil {
			return fmt.Errorf("artifact: failed to compute sha256 of %s: %w", f.Path, err)
		}
		if !strings.EqualFold(got, f.SHA256) {
			report.HashMismatches = append(report.HashMismatches, HashMismatch{Path: f.Path, Want: f.SHA256, Got: got})
		}
	}
	// 所有 bin/ 下的条目都是二进制；不能因 meta 把 mode 声明成 0644 就
	// 跳过架构检查（权限本身也由 meta 声明，攻击者可自己填）。
	if !opts.NoArch && strings.HasPrefix(f.Path, DirBin+"/") {
		if err := CheckExecutable(abs, meta.OS, meta.Arch); err != nil {
			report.ArchMismatches = append(report.ArchMismatches, err.Error())
		}
	}
	report.FilesChecked++
	return nil
}

// VerifyArchive 校验归档结构、大小、权限与（可选的）哈希，不解包。
func VerifyArchive(ctx context.Context, archivePath string, opts VerifyOptions) (*Report, error) {
	a, err := openArchive(archivePath)
	if err != nil {
		return nil, err
	}
	defer a.close()
	meta, _, err := a.readMeta()
	if err != nil {
		return nil, err
	}
	report := &Report{
		Source:  archivePath,
		Release: meta.Release,
		OS:      meta.OS,
		Arch:    meta.Arch,
	}
	seen := map[string]bool{MetaName: true}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := a.tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("artifact: failed to read archive: %w", err)
		}
		entry, ok := meta.Find(hdr.Name)
		if structuralEntryError(hdr, seen) != nil || !ok {
			report.Unknown = append(report.Unknown, hdr.Name)
			if _, err := io.Copy(io.Discard, a.tr); err != nil {
				return nil, err
			}
			continue
		}
		seen[hdr.Name] = true
		if err := verifyArchiveMember(a, hdr, entry, opts, report); err != nil {
			return nil, err
		}
	}
	for _, f := range meta.Files {
		if !seen[f.Path] {
			report.Missing = append(report.Missing, f.Path)
		}
	}
	sortStrings(report.Missing)
	sortStrings(report.Unknown)
	return report, nil
}

// verifyArchiveMember 校验归档里一个已知条目的 size/权限/架构/哈希。
func verifyArchiveMember(a *archiveReader, hdr *tar.Header, entry FileEntry, opts VerifyOptions, report *Report) error {
	report.FilesChecked++
	if hdr.Size != entry.Size {
		report.SizeMismatches = append(report.SizeMismatches, SizeMismatch{Path: entry.Path, Want: entry.Size, Got: hdr.Size})
	}
	wantMode, err := entry.FileMode()
	if err != nil {
		return err
	}
	if got := fs.FileMode(hdr.Mode).Perm(); got != wantMode.Perm() {
		report.ModeMismatches = append(report.ModeMismatches, ModeMismatch{Path: entry.Path, Want: wantMode, Got: got})
	}
	// 留出头部供架构嗅探，再把同一段数据接回哈希流，避免解包。
	var head [64]byte
	n, readErr := io.ReadFull(a.tr, head[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return fmt.Errorf("artifact: failed to read %s: %w", entry.Path, readErr)
	}
	if !opts.NoArch && strings.HasPrefix(entry.Path, DirBin+"/") {
		if err := checkExecutableInfo(sniffExecutable(bytes.NewReader(head[:n])), entry.Path, report.OS, report.Arch); err != nil {
			report.ArchMismatches = append(report.ArchMismatches, err.Error())
		}
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.MultiReader(bytes.NewReader(head[:n]), a.tr)); err != nil {
		return fmt.Errorf("artifact: failed to read %s: %w", entry.Path, err)
	}
	if !opts.NoHash && entry.SHA256 != "" {
		got := "sha256:" + hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, entry.SHA256) {
			report.HashMismatches = append(report.HashMismatches, HashMismatch{Path: entry.Path, Want: entry.SHA256, Got: got})
		}
	}
	return nil
}

// walkMaterial 遍历物料目录里的普通文件（相对路径）。
// 目录与符号链接不进入 walk；调用方按 meta 判断是否合法。
func walkMaterial(dir string, fn func(rel string, info fs.FileInfo)) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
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
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel), info)
		return nil
	})
}

func sortStrings(in []string) {
	if len(in) < 2 {
		return
	}
	sort.Slice(in, func(i, j int) bool { return in[i] < in[j] })
}
