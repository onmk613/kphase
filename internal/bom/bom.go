package bom

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/google/go-containerregistry/pkg/name"
	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/constants"
)

//go:embed bom.yaml
var bomYAML []byte

// 组件类别。顺序决定 artifact list 与打包的输出顺序。
const (
	CategoryRuntime = "runtime"
	CategoryCNI     = "cni"
	CategoryK8s     = "k8s"
	CategoryEtcd    = "etcd"
	CategoryNetwork = "network"
	CategoryAddon   = "addon"
	CategoryLB      = "lb"
	CategoryImage   = "image"
)

// CategoryNames 返回规范顺序的组件类别名。
func CategoryNames() []string {
	out := make([]string, len(categoryOrder))
	copy(out, categoryOrder)
	return out
}

// CategoryValid 报告 name 是否是已知的组件类别（Validate 与 CLI 的 --category 共用）。
func CategoryValid(name string) bool {
	return slices.Contains(categoryOrder, name)
}

// categoryOrder 是规范的输出顺序。
var categoryOrder = []string{
	CategoryK8s,
	CategoryEtcd,
	CategoryRuntime,
	CategoryCNI,
	CategoryNetwork,
	CategoryAddon,
	CategoryLB,
	CategoryImage,
}

// Component 是 BOM 中的一条条目。
type Component struct {
	Version string `json:"version"`
	// VersionPrefix 是 Version 的规范前导（"v" 或空）。version 覆盖输入可带
	// 或不带一个前导 v；归一化时按它写成唯一形式。未声明时沿用当前默认
	// Version 的前导 v，兼容没有该字段的自定义 BOM。
	VersionPrefix string `json:"versionPrefix,omitempty"`
	Category      string `json:"category"`
	// Source 是下载 URL 模板。占位符：{version}、{versiontrim}、{arch}、
	// {kubernetes}、{release}（后两个分别展开为 BOM 顶层的 kubernetes 与 release）。
	// 空值表示该组件不由网络下载。
	Source string `json:"source,omitempty"`
	// Binaries 列出该组件提供的可执行文件：纯文件名（不含路径分隔符、".."
	// 与空白），打包时从 Source 中提取它们并放到 bin/<category>/<name>。
	Binaries []string `json:"binaries,omitempty"`
	// Image 是该组件的完整镜像引用模板，例如
	// "registry.k8s.io/kube-proxy:{version}"。没有镜像的组件为空。
	// 没有全局仓库前缀：每个镜像都在这里写全，避免前缀叠加二义性。
	// 占位符与 Source 相同，但 {arch} 没有意义（镜像按平台由 layout 裁剪）。
	Image string `json:"image,omitempty"`
}

// BOM 是解析后的 Bill of Materials。
// bom.Load 返回的是所有调用方共享的同一个指针：BOM 视为不可变，需要改动
// （版本/镜像覆盖）时用 WithVersionOverrides/WithImageOverrides 得到副本。
type BOM struct {
	Release    string               `json:"release"`
	Kubernetes string               `json:"kubernetes"`
	Arch       []string             `json:"arch,omitempty"`
	Components map[string]Component `json:"components"`
}

// Load 返回内嵌的 BOM。
//
// 解析结果（含错误）在第一次调用时确定并缓存，sync.OnceValues 同时保证并发
// 调用安全。注意：返回的 *BOM 是所有调用方**共享**的，必须当作不可变——
// 任何字段都不应被就地修改（map/slice 也不例外）；要"改"请用 Clone 或
// With*Overrides 拿到副本。库里所有会改动 BOM 的函数都返回新对象，不碰入参。
var Load = sync.OnceValues(loadEmbedded)

func loadEmbedded() (*BOM, error) {
	// 节点二进制只加载 BOM（版本/来源）；物料哈希在 meta.json 里，
	// 不参与启动路径。
	return Parse(bomYAML)
}

// MustLoad 返回内嵌的 BOM，失败则 panic。只用于启动路径；
// 库代码请用 Load 并处理错误。
func MustLoad() *BOM {
	b, err := Load()
	if err != nil {
		panic(err)
	}
	return b
}

// Parse 解码并校验一份 BOM 文档。
func Parse(data []byte) (*BOM, error) {
	b := &BOM{}
	if err := yaml.UnmarshalStrict(data, b); err != nil {
		return nil, fmt.Errorf("parse BOM: %w", err)
	}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return b, nil
}

// Validate 检查 BOM 的各项不变量。
func (b *BOM) Validate() error {
	if b.Release == "" {
		return fmt.Errorf("bom: release is required")
	}
	release, err := ParseRelease(b.Release)
	if err != nil {
		return fmt.Errorf("bom: %w", err)
	}
	if b.Kubernetes == "" {
		return fmt.Errorf("bom: kubernetes version is required")
	}
	// release 是物料目录/节点身份的键，kubernetes 是组件与镜像的版本源；
	// 两者不一致时 6 个 k8s 组件会出现在一个“旧版本号”的 release 下，
	// 升级时只改一处就会留下自相矛盾的元数据。
	if release.Kubernetes != b.Kubernetes {
		return fmt.Errorf("bom: release %s targets kubernetes %s, but top-level kubernetes is %s (bump both together)",
			b.Release, release.Kubernetes, b.Kubernetes)
	}
	if err := validateArchs(b.Arch); err != nil {
		return err
	}
	if len(b.Components) == 0 {
		return fmt.Errorf("bom: components must not be empty")
	}
	if _, ok := b.Components["kphase"]; ok {
		return fmt.Errorf("bom: component \"kphase\" must not be in the BOM; kphase is shipped as a standalone binary")
	}
	// 按排序后的名字遍历：多个组件同时有问题时，报出的第一个错误必须稳定。
	for _, name := range b.Names() {
		if err := validateComponent(b, name, b.Components[name]); err != nil {
			return err
		}
	}
	// k8s 组件版本必须与 kubernetes 一致，否则控制面会出现版本偏差。
	// 整组固定 patch 时由 WithVersionOverrides 同步改写 kubernetes 与 release。
	// 清单必须来自 constants：硬编码组件列表会漏掉 kubectl，
	// 导致 kubectl 版本不一致时 Validate 依然通过。
	return validateKubernetesComponentVersions(b)
}

// validateArchs 校验 BOM 声明的目标架构（kphase 只支持 Linux amd64/arm64）。
func validateArchs(archs []string) error {
	if len(archs) == 0 {
		return fmt.Errorf("bom: arch must not be empty")
	}
	seen := map[string]bool{}
	for _, arch := range archs {
		if arch != "amd64" && arch != "arm64" {
			return fmt.Errorf("bom: unsupported arch %q (only amd64 and arm64)", arch)
		}
		if seen[arch] {
			return fmt.Errorf("bom: duplicate arch %q", arch)
		}
		seen[arch] = true
	}
	return nil
}

// validateComponent 校验一个组件的版本、前缀、类别、二进制名与镜像引用。
func validateComponent(b *BOM, name string, c Component) error {
	if c.Version == "" {
		return fmt.Errorf("bom: component %q has no version", name)
	}
	if c.VersionPrefix != "" && c.VersionPrefix != "v" {
		return fmt.Errorf("bom: component %q has unsupported versionPrefix %q (must be \"v\" or empty)", name, c.VersionPrefix)
	}
	if c.VersionPrefix != "" && !strings.HasPrefix(c.Version, c.VersionPrefix) {
		return fmt.Errorf("bom: component %q version %q does not start with versionPrefix %q", name, c.Version, c.VersionPrefix)
	}
	if c.Category == "" {
		return fmt.Errorf("bom: component %q has no category", name)
	}
	if !CategoryValid(c.Category) {
		return fmt.Errorf("bom: component %q has unknown category %q", name, c.Category)
	}
	if err := validateBinaries(name, c.Binaries); err != nil {
		return err
	}
	if c.Image != "" {
		if err := validateImageRef(b.expand(c.Image, c.Version)); err != nil {
			return fmt.Errorf("bom: component %q image %q: %w", name, c.Image, err)
		}
	}
	return nil
}

// validateBinaries 要求组件二进制列表里都是合法且不重复的纯文件名。
func validateBinaries(name string, binaries []string) error {
	seen := make(map[string]bool, len(binaries))
	for _, bin := range binaries {
		if err := validateBinaryName(bin); err != nil {
			return fmt.Errorf("bom: component %q binary %q: %w", name, bin, err)
		}
		if seen[bin] {
			return fmt.Errorf("bom: component %q lists binary %q twice", name, bin)
		}
		seen[bin] = true
	}
	return nil
}

// validateKubernetesComponentVersions 要求已声明的 k8s 组件版本与顶层一致。
func validateKubernetesComponentVersions(b *BOM) error {
	for _, name := range constants.KubernetesComponentNames() {
		if c, ok := b.Components[name]; ok && c.Version != b.Kubernetes {
			return fmt.Errorf("bom: component %q version %s does not match kubernetes %s", name, c.Version, b.Kubernetes)
		}
	}
	return nil
}

// validateBinaryName 要求 binaries 是纯文件名。
// 它会被拼成物料路径 bin/<category>/<name> 与节点上的 /usr/local/bin/<name>：
// 路径分隔符、".."/"."、空白或控制字符都可能让文件落到别处或让 shell/tar 解析出错。
func validateBinaryName(name string) error {
	if name == "" {
		return fmt.Errorf("binary name must not be empty")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("binary name %q must be a plain file name", name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("binary name %q must not contain path separators", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("binary name %q must not contain \"..\"", name)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("binary name %q must not contain whitespace or control characters", name)
		}
	}
	return nil
}

// Component 按名字返回组件。
func (b *BOM) Component(name string) (Component, bool) {
	c, ok := b.Components[name]
	return c, ok
}

// ComponentVersion 返回组件版本，未知时返回 ""。
func (b *BOM) ComponentVersion(name string) string { return b.Components[name].Version }

// Names 按规范顺序返回全部组件名。
func (b *BOM) Names() []string {
	out := make([]string, 0, len(b.Components))
	for name := range b.Components {
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool {
		ci, cj := b.Components[out[i]], b.Components[out[j]]
		if categoryRank(ci.Category) != categoryRank(cj.Category) {
			return categoryRank(ci.Category) < categoryRank(cj.Category)
		}
		return out[i] < out[j]
	})
	return out
}

func categoryRank(c string) int {
	for i, k := range categoryOrder {
		if k == c {
			return i
		}
	}
	return len(categoryOrder)
}

// SupportsArch 报告该 BOM 是否发布了某个架构。
func (b *BOM) SupportsArch(arch string) bool {
	return slices.Contains(b.Arch, arch)
}

// Image 是一条完整的镜像引用。
type Image struct {
	Component string
	Ref       string
}

// Reference 返回完整镜像引用，例如 registry.k8s.io/kube-proxy:<version>。
func (i Image) Reference() string { return i.Ref }

// Images 返回 BOM 声明的全部镜像，已按组件顺序去重。
func (b *BOM) Images() []Image {
	var out []Image
	seen := map[string]bool{}
	for _, name := range b.Names() {
		c := b.Components[name]
		if c.Image == "" {
			continue
		}
		ref := b.expand(c.Image, c.Version)
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, Image{Component: name, Ref: ref})
	}
	return out
}

// Image 返回组件的完整镜像引用。
func (b *BOM) Image(component string) (Image, error) {
	c, ok := b.Components[component]
	if !ok {
		return Image{}, fmt.Errorf("bom: unknown component %q", component)
	}
	if c.Image == "" {
		return Image{}, fmt.Errorf("bom: component %q has no image", component)
	}
	return Image{Component: component, Ref: b.expand(c.Image, c.Version)}, nil
}

// WithImageOverrides 返回应用了按组件镜像覆盖的 BOM 副本。
// 只允许覆盖 BOM 中原本有镜像的组件；覆盖值必须是写全的镜像引用。
func (b *BOM) WithImageOverrides(overrides map[string]string) (*BOM, error) {
	if b == nil {
		return nil, fmt.Errorf("bom: BOM is nil")
	}
	if len(overrides) == 0 {
		return b, nil
	}
	out := b.Clone()
	for _, component := range slices.Sorted(maps.Keys(overrides)) {
		ref := overrides[component]
		ref = strings.TrimSpace(ref)
		c, ok := out.Components[component]
		if !ok {
			return nil, fmt.Errorf("component %q is not in BOM release %s", component, b.Release)
		}
		if c.Image == "" {
			return nil, fmt.Errorf("component %q has no image to override", component)
		}
		if ref == "" {
			return nil, fmt.Errorf("component %q image must not be empty", component)
		}
		c.Image = ref
		out.Components[component] = c
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// validateImageRef 要求镜像地址写全（含 registry host），不接受依赖隐式 Docker Hub。
func validateImageRef(ref string) error {
	if strings.TrimSpace(ref) == "" {
		return fmt.Errorf("image reference must not be empty")
	}
	if strings.ContainsFunc(ref, unicode.IsSpace) {
		return fmt.Errorf("image reference must not contain whitespace")
	}
	first, _, ok := strings.Cut(ref, "/")
	if !ok || (!strings.ContainsAny(first, ".:") && first != "localhost") {
		return fmt.Errorf("must be a full image reference including registry host")
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	if !strings.ContainsAny(last, ":@") {
		return fmt.Errorf("must include an explicit tag or digest")
	}
	if _, err := name.ParseReference(ref); err != nil {
		return fmt.Errorf("invalid image reference: %w", err)
	}
	return nil
}

// expand 替换 BOM 占位符。
func (b *BOM) expand(tmpl, version string) string {
	r := strings.NewReplacer(
		"{version}", version,
		"{versiontrim}", strings.TrimPrefix(version, "v"),
		"{kubernetes}", b.Kubernetes,
		"{release}", b.Release,
	)
	return r.Replace(tmpl)
}

// SourceURL 返回组件在某个架构下的下载 URL。
// 架构占位符 {arch} 也会被替换。
func (b *BOM) SourceURL(component, arch string) (string, error) {
	c, ok := b.Components[component]
	if !ok {
		return "", fmt.Errorf("bom: unknown component %q", component)
	}
	if c.Source == "" {
		return "", fmt.Errorf("bom: component %q has no download source", component)
	}
	if !b.SupportsArch(arch) {
		return "", fmt.Errorf("bom: architecture %q is not supported by release %s", arch, b.Release)
	}
	return strings.ReplaceAll(b.expand(c.Source, c.Version), "{arch}", arch), nil
}
