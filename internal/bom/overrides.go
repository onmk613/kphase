package bom

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/onmk613/kphase/internal/constants"
)

// ComponentVersion 是 BOM 组件使用的宽松语义版本。
// 组件的版本格式来自上游，可能是 v1.2.3、v3.7.0、2.8 或 3.10.2。这里只把它
// 拆成数字段以确认字符串合法；kphase 不比较组件版本（任意版本都允许），
// 预发布/构建后缀也不参与任何判断。
type ComponentVersion struct {
	Major int
	Minor int
	Patch int
	Raw   string
}

// ParseComponentVersion 解析组件版本，例如 "v1.2.3"、"2.8" 或 "3.10.2"。
// 缺失的段补 0；"-" 与 "+" 之后的内容被丢弃。
func ParseComponentVersion(s string) (ComponentVersion, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return ComponentVersion{}, fmt.Errorf("empty component version")
	}
	v := ComponentVersion{Raw: raw}
	base := strings.TrimPrefix(strings.TrimPrefix(raw, "v"), "V")
	if i := strings.IndexAny(base, "-+"); i >= 0 {
		base = base[:i]
	}
	// strings.Split 至少返回一段，这里只会因段数过多失败。
	parts := strings.Split(base, ".")
	if len(parts) > 3 {
		return ComponentVersion{}, fmt.Errorf("invalid component version %q: expected major[.minor[.patch]]", raw)
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" {
			return ComponentVersion{}, fmt.Errorf("invalid component version %q: empty numeric segment", raw)
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return ComponentVersion{}, fmt.Errorf("invalid component version %q: %q is not a non-negative integer", raw, part)
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	return v, nil
}

// canonicalComponentVersion 把版本覆盖输入归一化成该组件在 BOM 中的规范写法。
// 输入可带可不带一个 v/V 前缀；输出使用 Component.VersionPrefix，未声明时
// 沿用默认 Version 的 v 风格。只做前导归一化和格式校验，不比较版本大小。
func canonicalComponentVersion(c Component, raw string) (string, error) {
	body := strings.TrimSpace(raw)
	if strings.HasPrefix(body, "v") || strings.HasPrefix(body, "V") {
		body = body[1:]
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", fmt.Errorf("version must not be empty")
	}
	if strings.HasPrefix(body, "v") || strings.HasPrefix(body, "V") {
		return "", fmt.Errorf("invalid component version %q: write the leading v at most once", raw)
	}
	if _, err := ParseComponentVersion(body); err != nil {
		return "", err
	}
	prefix := c.VersionPrefix
	if prefix == "" && (strings.HasPrefix(c.Version, "v") || strings.HasPrefix(c.Version, "V")) {
		prefix = "v"
	}
	return prefix + body, nil
}

// Clone 返回 BOM 的深拷贝。
func (b *BOM) Clone() *BOM {
	if b == nil {
		return nil
	}
	out := *b
	out.Arch = append([]string(nil), b.Arch...)
	out.Components = make(map[string]Component, len(b.Components))
	for name, c := range b.Components {
		out.Components[name] = cloneComponent(c)
	}
	return &out
}

func cloneComponent(c Component) Component {
	out := c
	out.Binaries = append([]string(nil), c.Binaries...)
	return out
}

// WithVersionOverrides 返回应用了给定组件版本后的 BOM 副本，并为每个非默认
// 固定版本附带人类可读的警告。
// 规则：
// - 组件必须存在于 BOM 中；
// - 任意版本都允许，只要求非空；
// - Kubernetes 组件必须**整组、同版本**地固定：固定为 vX.Y.Z 时，
// 全部 k8s 组件一起改成 vX.Y.Z，同时 BOM 的 kubernetes 与 release
// 改写为 vX.Y.Z / vX.Y.Z-kp.<n>；任意版本都允许，只告警；
// - 非默认版本没有预记录的上游哈希；包内文件哈希仍由 meta.json 记录。
//
// 没有任何实际改动（覆盖值都等于默认值）时返回 b 本身，不复制。
func (b *BOM) WithVersionOverrides(overrides map[string]string) (*BOM, []string, error) {
	if b == nil {
		return nil, nil, fmt.Errorf("bom: BOM is nil")
	}
	if len(overrides) == 0 {
		return b, nil, nil
	}
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)

	var warnings []string
	k8sPins := map[string]string{}
	changed := map[string]string{}
	for _, name := range names {
		version := strings.TrimSpace(overrides[name])
		if version == "" {
			return nil, nil, fmt.Errorf("component %q: version must not be empty", name)
		}
		c, ok := b.Components[name]
		if !ok {
			return nil, nil, fmt.Errorf("component %q is not in BOM release %s", name, b.Release)
		}
		version, err := canonicalComponentVersion(c, version)
		if err != nil {
			return nil, nil, fmt.Errorf("component %q: %w", name, err)
		}
		// Kubernetes 组件整组处理：先收集，循环结束后统一校验与应用，
		// 避免"只改了一部分"就落盘出半套版本。
		if c.Category == CategoryK8s || constants.IsKubernetesComponent(name) {
			k8sPins[name] = version
			continue
		}
		if version == c.Version {
			continue
		}
		changed[name] = version
		warnings = append(warnings, fmt.Sprintf(
			"component %s is pinned to non-default version %s (default %s); kphase only guarantees the default version, compatibility is the operator's responsibility",
			name, version, b.Components[name].Version))
		if c.Category == CategoryEtcd || c.Category == CategoryRuntime || c.Category == CategoryCNI {
			warnings = append(warnings, fmt.Sprintf(
				"component %s is a node-level component; for a non-default version, rebuild the node with the matching artifacts", name))
		}
	}
	out := b
	if len(changed) > 0 {
		out = b.Clone()
		for name, version := range changed {
			c := out.Components[name]
			c.Version = version
			out.Components[name] = c
		}
	}
	if len(k8sPins) > 0 {
		// applyKubernetesGroup 就地修改：有改动时必须先拿到副本。
		if out == b && kubernetesGroupDiffers(b, k8sPins) {
			out = b.Clone()
		}
		w, err := out.applyKubernetesGroup(k8sPins)
		if err != nil {
			return nil, nil, err
		}
		warnings = append(warnings, w...)
	}
	if out != b {
		if err := out.Validate(); err != nil {
			return nil, nil, err
		}
	}
	return out, warnings, nil
}

// kubernetesGroupDiffers 报告整组固定是否会改变 BOM（版本与基线不同）。
// 组不完整或组内不一致的情况交给 applyKubernetesGroup 报错。
func kubernetesGroupDiffers(b *BOM, pins map[string]string) bool {
	for _, name := range b.kubernetesComponentNames() {
		if v, ok := pins[name]; ok && v != b.Kubernetes {
			return true
		}
	}
	return false
}

// applyKubernetesGroup 把整组 k8s 组件固定到同一个 patch，并同步 BOM 的
// kubernetes 与 release。就地修改 b；调用方负责只在有改动时传入副本。
// 为什么必须整组：控制面三件套（apiserver/kcm/scheduler）上游要求同版本，
// kubelet 不得新于 apiserver；即使不限制版本范围，也不允许单组件漂移。
// 为什么必须改写 kubernetes/release：Validate 要求 k8s 组件版本与 BOM 的
// kubernetes 一致，而 release 是清单与 kphase-cluster 记录的键。若只改组件
// 而不改 release，两个内容不同的包会共用同一个 release，运维与审计都无法
// 区分它们实际包含哪个版本。
func (b *BOM) applyKubernetesGroup(pins map[string]string) ([]string, error) {
	group := b.kubernetesComponentNames()
	if len(group) == 0 {
		return nil, fmt.Errorf("bom: BOM has no Kubernetes components; cannot pin versions")
	}
	missing := make([]string, 0, len(group))
	for _, name := range group {
		if _, ok := pins[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf(
			"kubernetes components must be pinned as a group (%s): missing %s; pinning only some of them would cause control plane version skew",
			strings.Join(group, ", "), strings.Join(missing, ", "))
	}

	version := pins[group[0]]
	var conflicts []string
	for _, name := range group {
		if pins[name] != version {
			conflicts = append(conflicts, fmt.Sprintf("%s=%s", name, pins[name]))
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return nil, fmt.Errorf("kubernetes components must all use the same version: %s=%s, conflicting: %s",
			group[0], version, strings.Join(conflicts, ", "))
	}

	if _, err := ParseComponentVersion(version); err != nil {
		return nil, fmt.Errorf("component %q: %w", group[0], err)
	}
	if version == b.Kubernetes {
		// 与 BOM 基线一致：视为没有覆盖，不改写 release。
		return nil, nil
	}

	baseline := b.Kubernetes
	release := rebuildRelease(b.Release, version)
	for _, name := range group {
		c := b.Components[name]
		c.Version = version
		b.Components[name] = c
	}
	b.Kubernetes = version
	b.Release = release
	return []string{fmt.Sprintf(
		"Kubernetes components pinned as a group to %s (BOM default %s); release recorded as %s; artifacts, meta, and node records will all use this version. kphase only guarantees the default version, compatibility is the operator's responsibility",
		version, baseline, release)}, nil
}

// kubernetesComponentNames 返回 BOM 里全部 Kubernetes 组件（按名字排序）。
func (b *BOM) kubernetesComponentNames() []string {
	out := make([]string, 0, 6)
	for name, c := range b.Components {
		if c.Category == CategoryK8s || constants.IsKubernetesComponent(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// rebuildRelease 把 release 的 Kubernetes 部分替换为 kubernetes，保留 kp.N。
func rebuildRelease(current, kubernetes string) string {
	r, err := ParseRelease(current)
	if err != nil {
		return kubernetes
	}
	return Release{Kubernetes: kubernetes, Patch: r.Patch, Revision: r.Revision}.String()
}

// ApplyOverrides 依次应用版本覆盖与按组件镜像覆盖，返回新的 BOM。
// warn 接收版本覆盖产生的告警（调用方决定输出到 reporter 还是 stderr）；
// 版本覆盖失败时不会应用镜像覆盖，避免半套覆盖落盘。
func ApplyOverrides(b *BOM, versions, images map[string]string, warn func(string)) (*BOM, error) {
	if b == nil {
		return nil, fmt.Errorf("bom: BOM is nil")
	}
	if len(versions) > 0 {
		withVersions, warnings, err := b.WithVersionOverrides(versions)
		if err != nil {
			return nil, err
		}
		for _, w := range warnings {
			if warn != nil {
				warn(w)
			}
		}
		b = withVersions
	}
	if len(images) > 0 {
		withImages, err := b.WithImageOverrides(images)
		if err != nil {
			return nil, err
		}
		b = withImages
	}
	return b, nil
}
