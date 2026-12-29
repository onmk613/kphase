package runtime

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// ConfigDecision 描述受管配置变更后运行时需要执行的动作。
type ConfigDecision string

// 动作分级。
const (
	// DecisionNone 没有配置变更，不做任何动作。
	DecisionNone ConfigDecision = "none"
	// DecisionReload：只有 certs.d（镜像仓库）变化，containerd 热加载，
	// 不执行任何 systemd 动作。
	DecisionReload ConfigDecision = "reload"
	// DecisionRestart config.toml 或其它受管文件变化：必须重启运行时。
	DecisionRestart ConfigDecision = "restart"
)

// Plan 是一次 ApplyConfig 的结果，供 phase 决定后续动作。
type Plan struct {
	// Decision 是重新加载/重启判定。
	Decision ConfigDecision
}

// configPath 返回受管的 containerd 配置路径。
func configPath(paths constants.Paths) string {
	return render.ContainerdConfigPathAt(paths)
}

// certsDir 返回受管的 certs.d 目录。
func certsDir(paths constants.Paths) string {
	return render.ContainerdCertsDirAt(paths)
}

// hostsTomlName 是 containerd 在 certs.d/<host>/ 下读取的文件名。
const hostsTomlName = "hosts.toml"

// ManagedRegistryHosts 返回 worker.runtime.containerd.registries 里声明的全部
// registry host（mirrors 与 configs 键的并集，已排序）。它们是 certs.d 下唯一
// 由 kphase 托管的目录；返回空切片（而不是 nil）表示"没有声明任何仓库"。
func ManagedRegistryHosts(cfg clusterconfig.RuntimeSpec) []string {
	seen := map[string]bool{}
	for host := range cfg.Containerd.Registries.Mirrors {
		if host = strings.TrimSpace(host); host != "" {
			seen[host] = true
		}
	}
	for host := range cfg.Containerd.Registries.Configs {
		if host = strings.TrimSpace(host); host != "" {
			seen[host] = true
		}
	}
	return sortedHosts(seen)
}

// sortedHosts 返回去重后排序的 host 列表；空集合返回空切片而不是 nil，
// 以便 LiveSpec 区分"没有声明仓库"与"未知（nil）"。
func sortedHosts(seen map[string]bool) []string {
	out := slices.Sorted(maps.Keys(seen))
	if out == nil {
		return []string{}
	}
	return out
}

// ClassifyChanges 返回变更对应的动作决策。
// 判定规则（唯一规则，调用方与 phase 共用）：
// - 没有变更 → none；
// - 变更里出现 config.toml → restart；
// - 变更里出现 certs.d 之外的任何路径 → restart（保守，宁多一次重启）；
// - 其余（只有 certs.d 下的文件） → reload（containerd 热加载，不重启）。
func ClassifyChanges(config string, certs string, changes []render.FileChange) ConfigDecision {
	if len(changes) == 0 {
		return DecisionNone
	}
	prefix := strings.TrimSuffix(certs, "/") + "/"
	for _, ch := range changes {
		path := ch.File.Path
		if path == config {
			return DecisionRestart
		}
		if strings.HasPrefix(path, prefix) {
			continue
		}
		return DecisionRestart
	}
	return DecisionReload
}

// ManagedFiles 返回渲染结果中由 containerd 托管的文件（config.toml + certs.d）。
func ManagedFiles(spec *render.Spec) []render.File {
	if spec == nil {
		return nil
	}
	out := make([]render.File, 0, len(spec.Files))
	for _, f := range spec.Files {
		if f.Component == ComponentContainerd {
			out = append(out, f)
		}
	}
	return out
}

// managedSpec 只保留 containerd 的受管文件，避免把其它组件的差异算进来。
func managedSpec(spec *render.Spec) *render.Spec {
	out := &render.Spec{}
	if spec == nil {
		return out
	}
	for _, f := range ManagedFiles(spec) {
		out.Add(f)
	}
	out.Sort()
	return out
}

// fileMode 返回普通文件的权限位（不含类型位）。
func fileMode(path string) (uint32, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("failed to read permissions for %s: %w", path, err)
	}
	return uint32(info.Mode().Perm()), nil
}

// ConfigHash 计算一组受管文件的稳定摘要（路径 + 权限 + 内容）。
func ConfigHash(files []render.File) string {
	spec := &render.Spec{Files: append([]render.File(nil), files...)}
	spec.Sort()
	return spec.Hash()
}

// DesiredConfigHash 返回渲染结果中受管配置的摘要；没有受管文件时返回空串。
func DesiredConfigHash(spec *render.Spec) string {
	files := ManagedFiles(spec)
	if len(files) == 0 {
		return ""
	}
	return ConfigHash(files)
}

// managedHostsFromSpec 从渲染结果里提取受管的 registry host：certs.d/<host>/… 路径里
// certs.d 之后的第一段。渲染结果与配置同源，因此 ApplyConfig 用它决定"变更前"
// 要读哪些 hosts.toml；没有仓库文件时返回空切片（不是 nil）。
func managedHostsFromSpec(paths constants.Paths, spec *render.Spec) []string {
	prefix := strings.TrimSuffix(certsDir(paths), "/") + "/"
	seen := map[string]bool{}
	for _, f := range ManagedFiles(spec) {
		rest, ok := strings.CutPrefix(f.Path, prefix)
		if !ok {
			continue
		}
		if host, _, _ := strings.Cut(rest, "/"); host != "" {
			seen[host] = true
		}
	}
	return sortedHosts(seen)
}

// LiveSpec 读取磁盘上受管的 containerd 配置：config.toml，加上 certs.d 下受管的
// hosts.toml。权限位必须记录**磁盘上的真实值**：渲染侧 certs.d/hosts.toml 是 0600
// （含 registry 凭据），如果这里硬编码 0644，ComputeChanges 每次都会判成
// "权限漂移"，runtime phase 永远不收敛，且每次 repair 都多一份备份。
//
// hosts 是配置里声明的 registry host（见 ManagedRegistryHosts）：
//   - 非 nil：只有 certs.d/<host>/hosts.toml（host ∈ hosts）算受管。用户为其他仓库
//     自建的 hosts.toml/证书不在 kphase 的管理范围，node repair 不会把它当残留删掉；
//   - nil：退回"certs.d 下全部普通文件都受管"的旧语义，仅供拿不到配置的调用方使用。
//
// 代价：从配置里删除一个仓库后，它的 hosts.toml 不再被 repair 清理（需要 reset --purge
// 或手工删除）；这是"宁可不删，也不能删用户凭据"的取舍。
func LiveSpec(paths constants.Paths, hosts []string) (*render.Spec, error) {
	spec := &render.Spec{}
	cfg := configPath(paths)
	switch data, err := os.ReadFile(cfg); {
	case err == nil:
		mode, statErr := fileMode(cfg)
		if statErr != nil {
			return nil, statErr
		}
		spec.Add(render.File{
			Path: cfg, Content: data, Mode: mode,
			Component: ComponentContainerd, Kind: render.KindConf, OnChange: render.ActionRestart,
		})
	case os.IsNotExist(err):
	default:
		return nil, fmt.Errorf("failed to read %s: %w", cfg, err)
	}

	dir := certsDir(paths)
	if hosts != nil {
		for _, host := range hosts {
			path := filepath.Join(dir, host, hostsTomlName)
			if err := addLiveFile(spec, path); err != nil {
				return nil, err
			}
		}
		spec.Sort()
		return spec, nil
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		return addLiveFile(spec, p)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to walk %s: %w", dir, err)
	}
	spec.Sort()
	return spec, nil
}

// addLiveFile 把磁盘上的一个受管文件加入 spec；不存在时静默跳过。
func addLiveFile(spec *render.Spec, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	mode, merr := fileMode(path)
	if merr != nil {
		return merr
	}
	spec.Add(render.File{
		Path: path, Content: data, Mode: mode,
		Component: ComponentContainerd, Kind: render.KindConf, OnChange: render.ActionNone,
	})
	return nil
}
