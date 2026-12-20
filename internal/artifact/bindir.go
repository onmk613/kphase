package artifact

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/util/fsutil"
)

// BinaryRef 是一个已定位的二进制。
type BinaryRef struct {
	// Path 是磁盘上的路径（root 为绝对路径时也是绝对路径）。
	Path string
	// SHA256 是 meta 记录的内容哈希；没有 meta 时为空。
	SHA256 string
}

// Verify 校验已定位二进制的内容与 meta 记录一致。
// 没有 meta 记录（SHA256 为空）时只做"普通文件 + 可读"检查。
// 所有把物料复制到 /usr/local/bin 的调用方都必须调用它：以前 kubelet 阶段
// 校验、runtime 阶段不校验，两条路径的完整性保证不一致。
func (r BinaryRef) Verify() error {
	info, err := os.Stat(r.Path)
	if err != nil {
		return fmt.Errorf("failed to read artifact file %s: %w", r.Path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("artifact file %s is not a regular file", r.Path)
	}
	if r.SHA256 == "" {
		return nil
	}
	sum, err := fsutil.SHA256File(r.Path)
	if err != nil {
		return fmt.Errorf("failed to read artifact file %s: %w", r.Path, err)
	}
	if !strings.EqualFold(sum, r.SHA256) {
		return fmt.Errorf("content of artifact file %s does not match meta (got %s, want %s): the artifact is corrupt; re-import it",
			r.Path, sum, r.SHA256)
	}
	return nil
}

// LoadMetaOptional 读取物料根目录下的 meta.json。
// 不存在时返回 (nil, nil)——"手工物料/无 meta"是允许的布局；
// 存在但损坏时返回错误：损坏的清单不能静默退化成"不校验哈希"。
func LoadMetaOptional(root string) (*Meta, error) {
	p := filepath.Join(root, MetaName)
	if !fsutil.FileExists(p) {
		return nil, nil
	}
	m, err := LoadMetaFile(p)
	if err != nil {
		return nil, fmt.Errorf("failed to read artifact manifest %s: %w", p, err)
	}
	return m, nil
}

// LocateBinary 按统一优先级定位一个二进制：meta 记录 → bin/<category>/<name>。
// m 为 nil 表示物料没有 meta.json；调用方应直接传入 LoadMetaOptional 的结果，
// 不要在出错时吞掉错误再传 nil。
func LocateBinary(root string, m *Meta, component, name, category string) (BinaryRef, error) {
	candidates := make([]string, 0, 2)
	ref := BinaryRef{}
	cat := category
	if e, ok := metaEntry(m, component, name); ok {
		cat = categoryOf(e)
		ref.SHA256 = e.SHA256
		candidates = append(candidates, filepath.Join(root, filepath.FromSlash(e.Path)))
	}
	if cat != "" {
		candidates = append(candidates, filepath.Join(root, BundlePath(cat, name)))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			ref.Path = candidate
			return ref, nil
		}
	}
	return BinaryRef{}, fmt.Errorf("artifact does not contain %s (component=%s, category=%s): expected %s",
		name, component, category, filepath.Join(root, DirBin, category, name))
}

// metaEntry 在 meta 里查找一个二进制条目；优先精确 component，其次按文件名兜底。
func metaEntry(m *Meta, component, name string) (FileEntry, bool) {
	if m == nil {
		return FileEntry{}, false
	}
	var fallback FileEntry
	found := false
	for _, f := range m.Files {
		if !strings.HasPrefix(f.Path, DirBin+"/") || path.Base(f.Path) != name {
			continue
		}
		if f.Component == component {
			return f, true
		}
		if f.Component == "" && !found {
			fallback, found = f, true
		}
	}
	return fallback, found
}

// categoryOf 返回条目所属的 bin 类别。
func categoryOf(e FileEntry) string {
	if e.Category != "" {
		return e.Category
	}
	rest := strings.TrimPrefix(e.Path, DirBin+"/")
	parts := strings.Split(rest, "/")
	if len(parts) >= 2 {
		return parts[0]
	}
	return ""
}
