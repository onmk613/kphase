package artifact

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/material"
)

// FormatVersion 是 meta.json 的 schema 版本。
// 只接受当前版本：物料格式不向前兼容，旧包必须重新打包。
const FormatVersion = 3

// 物料根目录下的格式自带条目。
const (
	// MetaName 是物料清单，也是归档的第一个条目。
	MetaName = "meta.json"
	// CompleteName 记录一次成功的 load（归档摘要与时间），用于幂等。
	CompleteName = ".complete"
)

// 物料目录布局。
const (
	// DirBin 存放组件二进制：bin/<category>/<name>。
	DirBin = "bin"
	// DirImages 存放去重后的 OCI 镜像布局。
	DirImages = "images"
)

// maxMetaSize 限制 meta.json 的读取大小。
const maxMetaSize = 64 << 20

// BundlePath 返回二进制在物料内的规范路径：bin/<category>/<name>。
func BundlePath(category, name string) string { return path.Join(DirBin, category, name) }

// Meta 是物料清单（meta.json）。
// Files 列出物料内所有普通文件；SHA256 为空表示该文件不记录哈希（仍校验大小）。
type Meta struct {
	FormatVersion int `json:"formatVersion"`
	// Release 是打出这份物料的 kphase 发行版本（v<k8s>-kp.<n>.<m>），仅作来源记录，
	// 不参与物料匹配；同一物料线的任意修订打出的是同一份物料。
	Release string `json:"release"`
	// MaterialKey 是物料身份（见 internal/material）：官方默认物料是物料线
	// v<k8s>-kp.<n>，站点物料是 v<k8s>-x-<hash>。物料目录按它定位。
	MaterialKey string           `json:"materialKey,omitempty"`
	Kubernetes  string           `json:"kubernetes"`
	Arch        string           `json:"arch"`
	OS          string           `json:"os"`
	Created     time.Time        `json:"created"`
	Builder     string           `json:"builder,omitempty"`
	Components  []ComponentEntry `json:"components,omitempty"`
	Images      []ImageEntry     `json:"images,omitempty"`
	Files       []FileEntry      `json:"files,omitempty"`

	// index 是 Files 的路径索引（ParseMeta 后构建；Find 首次调用时懒加载）。
	// 解包与校验对每个 tar 条目都要查一次 meta，线性查找在大物料上是 O(n²)。
	// Normalize 会清空它；直接修改 Files 的调用方不应持有旧索引。
	index map[string]FileEntry
}

// FileEntry 描述物料内的一个普通文件。
type FileEntry struct {
	// Path 是物料内相对路径，用斜杠分隔。
	Path string `json:"path"`
	// SHA256 是内容摘要，形式为 "sha256:<hex>"；为空表示未记录。
	SHA256 string `json:"sha256,omitempty"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// Mode 是八进制权限字符串，例如 "0755"。
	Mode string `json:"mode"`
	// Component 是该文件所属的 BOM 组件（如果有）。
	Component string `json:"component,omitempty"`
	// Category 是组件的 BOM 分类（如果有）。
	Category string `json:"category,omitempty"`
}

// ImageEntry 描述物料内的一个 OCI 镜像。
type ImageEntry struct {
	Component string `json:"component,omitempty"`
	Reference string `json:"reference"`
	Digest    string `json:"digest,omitempty"`
	Platform  string `json:"platform,omitempty"`
}

// ComponentEntry 记录物料内的一个组件版本。
type ComponentEntry struct {
	Name     string `json:"name"`
	Category string `json:"category,omitempty"`
	Version  string `json:"version"`
}

// FileMode 解析文件条目的八进制模式：只接受 3–4 位八进制数字（"755"、"0755"），
// 且不得超过 0777。为空时返回 0644。
// 以前用 Sscanf("%o")：它会接受 "0o755"、"755xyz" 这类前缀合法的脏值并静默截断，
// 这里改为整串严格解析。
func (f FileEntry) FileMode() (fs.FileMode, error) {
	mode, err := parseFileMode(f.Mode)
	if err != nil {
		return 0, fmt.Errorf("artifact: file %s has invalid mode %q: %w", f.Path, f.Mode, err)
	}
	return mode, nil
}

// parseFileMode 是 FileMode 的纯函数形式：空串视为 0644。
func parseFileMode(s string) (fs.FileMode, error) {
	if s == "" {
		return 0o644, nil
	}
	if len(s) < 3 || len(s) > 4 {
		return 0, fmt.Errorf("must be 3-4 octal digits")
	}
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("not a valid octal number")
	}
	if n > 0o777 {
		return 0, fmt.Errorf("exceeds 0777")
	}
	return fs.FileMode(n).Perm(), nil
}

// Normalize 就地规范化清单：按各自的自然键去重并排序，
// 保证同样的内容得到同样的 meta.json 字节。
func (m *Meta) Normalize() {
	if m == nil {
		return
	}
	m.Files = normalizeByKey(m.Files, func(f FileEntry) string { return f.Path })
	m.Images = normalizeImages(m.Images)
	m.Components = normalizeByKey(m.Components, func(c ComponentEntry) string { return c.Name })
	m.index = nil
}

func normalizeByKey[T any](in []T, key func(T) string) []T {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]T, 0, len(in))
	for _, item := range in {
		k := key(item)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

func normalizeImages(in []ImageEntry) []ImageEntry {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]int, len(in))
	out := make([]ImageEntry, 0, len(in))
	for _, img := range in {
		if i, ok := seen[img.Reference]; ok {
			if out[i].Digest == "" {
				out[i].Digest = img.Digest
			}
			if out[i].Platform == "" {
				out[i].Platform = img.Platform
			}
			if out[i].Component == "" {
				out[i].Component = img.Component
			}
			continue
		}
		seen[img.Reference] = len(out)
		out = append(out, img)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Reference < out[j].Reference })
	return out
}

// Validate 校验 meta.json 的不变量。
// Material 返回物料身份 key。旧格式 meta 没有 materialKey 时退回 release 的
// 物料线（v<k8s>-kp.<n>），与官方默认物料的目录命名一致。
func (m *Meta) Material() string {
	if m == nil {
		return ""
	}
	if m.MaterialKey != "" {
		return m.MaterialKey
	}
	if rel, err := bom.ParseRelease(m.Release); err == nil {
		return rel.MaterialLine()
	}
	return ""
}

func (m *Meta) Validate() error {
	if m == nil {
		return fmt.Errorf("artifact: meta is empty")
	}
	if m.FormatVersion != FormatVersion {
		return fmt.Errorf("artifact: unsupported artifact format version %d (this version supports only %d; old artifacts must be repacked)", m.FormatVersion, FormatVersion)
	}
	if m.Release == "" {
		return fmt.Errorf("artifact: meta is missing release")
	}
	if m.MaterialKey != "" {
		if err := material.ValidateKey(m.MaterialKey); err != nil {
			return fmt.Errorf("artifact: %w", err)
		}
	}
	rel, err := bom.ParseRelease(m.Release)
	if err != nil {
		return fmt.Errorf("artifact: invalid meta release: %w", err)
	}
	if m.Kubernetes == "" {
		return fmt.Errorf("artifact: meta is missing kubernetes")
	}
	if m.Kubernetes != rel.Kubernetes {
		return fmt.Errorf("artifact: meta release=%s corresponds to Kubernetes=%s, but meta declares Kubernetes=%s",
			m.Release, rel.Kubernetes, m.Kubernetes)
	}
	if m.OS == "" || m.Arch == "" {
		return fmt.Errorf("artifact: meta is missing os/arch")
	}
	if err := validateFiles(m.Files); err != nil {
		return err
	}
	if err := validateImages(m.Images); err != nil {
		return err
	}
	return validateComponents(m.Components)
}

// validateFiles 校验文件条目的路径、大小、摘要、权限与重复。
func validateFiles(files []FileEntry) error {
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		if err := validateFileEntry(f); err != nil {
			return err
		}
		if seen[f.Path] {
			return fmt.Errorf("artifact: meta contains duplicate path %q", f.Path)
		}
		seen[f.Path] = true
	}
	return nil
}

func validateFileEntry(f FileEntry) error {
	if f.Path == "" {
		return fmt.Errorf("artifact: meta contains an entry with an empty path")
	}
	if err := ValidateBundlePath(f.Path); err != nil {
		return fmt.Errorf("artifact: meta entry %q: %w", f.Path, err)
	}
	if IsReservedPath(f.Path) {
		return fmt.Errorf("artifact: meta entry %q is reserved by the format and cannot appear in files", f.Path)
	}
	if f.Size < 0 {
		return fmt.Errorf("artifact: file %s has a negative size", f.Path)
	}
	if f.SHA256 != "" {
		if _, err := NormalizeDigest(f.SHA256); err != nil {
			return fmt.Errorf("artifact: file %s has invalid sha256 %q: %w", f.Path, f.SHA256, err)
		}
	}
	// 权限规则只有一份：Validate 与解包/校验都走 FileMode。
	if _, err := f.FileMode(); err != nil {
		return err
	}
	return nil
}

func validateImages(images []ImageEntry) error {
	for _, img := range images {
		if img.Reference == "" {
			return fmt.Errorf("artifact: an image entry has an empty reference")
		}
		if img.Digest != "" {
			if _, err := NormalizeDigest(img.Digest); err != nil {
				return fmt.Errorf("artifact: image %s has invalid digest %q: %w", img.Reference, img.Digest, err)
			}
		}
	}
	return nil
}

func validateComponents(components []ComponentEntry) error {
	for _, c := range components {
		if c.Name == "" {
			return fmt.Errorf("artifact: a component entry has no name")
		}
	}
	return nil
}

// Find 返回某个路径对应的文件条目。
// 通过 ParseMeta/LoadMeta 得到的 Meta 带路径索引，查找是 O(1)；
// 直接构造的 Meta 在首次调用时懒建索引（因此不要在并发修改 Files 的同时调用）。
func (m *Meta) Find(p string) (FileEntry, bool) {
	if m == nil {
		return FileEntry{}, false
	}
	if m.index == nil {
		m.buildIndex()
	}
	f, ok := m.index[p]
	return f, ok
}

// buildIndex 按路径建立 Files 的索引；重复路径时以先出现者为准（与线性查找一致）。
func (m *Meta) buildIndex() {
	m.index = make(map[string]FileEntry, len(m.Files))
	for _, f := range m.Files {
		if _, exists := m.index[f.Path]; !exists {
			m.index[f.Path] = f
		}
	}
}

// CheckPlatform 校验物料声明的目标 OS/架构是否与当前节点一致。
func (m *Meta) CheckPlatform(goos, goarch string) error {
	if m == nil {
		return fmt.Errorf("artifact: meta is empty")
	}
	if m.OS == "" || m.Arch == "" {
		return fmt.Errorf("artifact: meta is missing os/arch")
	}
	if m.OS != goos {
		return fmt.Errorf("artifact: the artifact targets OS %s, but the current node is %s", m.OS, goos)
	}
	if m.Arch != goarch {
		return fmt.Errorf("artifact: the artifact targets architecture %s, but the current node is %s; use an artifact built for this architecture", m.Arch, goarch)
	}
	return nil
}

// TotalSize 返回物料内所有文件的大小之和。
func (m *Meta) TotalSize() int64 {
	if m == nil {
		return 0
	}
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// IsReservedPath 报告某个路径是否由物料格式自身占用。
func IsReservedPath(p string) bool {
	return p == MetaName || p == CompleteName
}

// LoadMeta 从物料目录读取 meta.json。
func LoadMeta(dir string) (*Meta, error) {
	return LoadMetaFile(path.Join(dir, MetaName))
}

// LoadMetaFile 读取并校验一个 meta.json 文件。
func LoadMetaFile(p string) (*Meta, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to read %s: %w", p, err)
	}
	m, err := ParseMeta(data)
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to parse %s: %w", p, err)
	}
	return m, nil
}

// ParseMeta 解析并校验 meta.json 字节。
// 严格模式：未知字段、尾随多余内容一律拒绝。meta.json 是物料的唯一权威，
// 带未知字段的清单意味着它来自另一个版本的打包器，不能猜它的含义。
func ParseMeta(data []byte) (*Meta, error) {
	if len(data) > maxMetaSize {
		return nil, fmt.Errorf("artifact: meta.json exceeds the %d-byte limit", maxMetaSize)
	}
	var m Meta
	if err := jsonx.UnmarshalStrict(data, &m); err != nil {
		return nil, decodeError(err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	m.buildIndex()
	return &m, nil
}

// decodeError 给常见 JSON 错误加上下文，同时保留 errors.Is/As 能力。
// 不带 "artifact:" 前缀：调用方（LoadMetaFile、归档读取）会再加上文件名。
func decodeError(err error) error {
	var syntax *jsonx.SyntacticError
	var sem *jsonx.SemanticError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("not valid JSON (at offset %d): %w", syntax.ByteOffset, err)
	case errors.As(err, &sem):
		if errors.Is(sem, jsonx.ErrUnknownName) {
			return fmt.Errorf("unknown field %s: %w", sem.JSONPointer, err)
		}
		return fmt.Errorf("field %s has the wrong type: %w", sem.JSONPointer, err)
	}
	return err
}

// MarshalMeta 确定性地校验并序列化 meta.json。
func MarshalMeta(m *Meta) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("artifact: meta is empty")
	}
	clone := *m
	clone.Normalize()
	if clone.FormatVersion == 0 {
		clone.FormatVersion = FormatVersion
	}
	if !clone.Created.IsZero() {
		clone.Created = clone.Created.UTC()
	}
	if err := clone.Validate(); err != nil {
		return nil, err
	}
	data, err := jsonx.MarshalIndent(&clone)
	if err != nil {
		return nil, fmt.Errorf("artifact: failed to serialize meta: %w", err)
	}
	return append(data, '\n'), nil
}

// NormalizeDigest 把 sha256 规范化为 "sha256:<hex>"。
// 接受带前缀或不带前缀的 64 位十六进制；其他算法一律拒绝。
func NormalizeDigest(sum string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(sum))
	s = strings.TrimPrefix(s, "sha256:")
	if len(s) != 64 {
		return "", fmt.Errorf("digest %q is not a sha256 digest (expected 64 hex characters)", sum)
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("digest %q is not valid hex: %w", sum, err)
	}
	return "sha256:" + s, nil
}
