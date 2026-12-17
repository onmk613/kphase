package bundle

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/pack"
)

// loadPlan 解析本次命令使用的集群配置与 BOM。
// 有 -f 或本机 /usr/local/kphase/cluster.yaml 时按集群覆盖版本；否则退回内嵌 BOM。
func loadPlan(opts *options.GlobalOptions) (*bom.BOM, error) {
	if _, exists := opts.ClusterConfigPath(); exists {
		cluster, err := opts.LoadCluster()
		if err != nil {
			return nil, err
		}
		return opts.EffectiveBOM(cluster)
	}
	return bom.MustLoad(), nil
}

// resolveArch 解析 --arch；为空时使用与 pack 相同的默认架构（linux/amd64）。
// list 一次只列一个架构；pack 可以一次出多个架构。
// OS 的合法性由 pack.ParseArchSpec 保证（只接受 linux），这里只限制单架构。
func resolveArch(b *bom.BOM, flag string) (string, error) {
	spec := strings.TrimSpace(flag)
	if spec == "" {
		spec = pack.DefaultArch
	}
	_, arches, err := pack.ParseArchSpec(spec)
	if err != nil {
		return "", err
	}
	if len(arches) != 1 {
		return "", fmt.Errorf("一次只支持一个架构（%s）；请分别用 --arch 执行", strings.Join(arches, ", "))
	}
	arch := arches[0]
	if b == nil || !b.SupportsArch(arch) {
		supported := ""
		if b != nil {
			supported = strings.Join(b.Arch, ", ")
		}
		return "", fmt.Errorf("架构 %q 不在 BOM 的 arch 列表里（%s）", arch, supported)
	}
	return arch, nil
}

// releaseDir 返回某个 release 的物料目录。
// release 会成为目录名：即使调用方绕过 BOM/meta 校验，也必须先证明它是合法
// release，并且最终路径确实位于 artifacts 根目录之内。
func releaseDir(opts *options.GlobalOptions, release string) (string, error) {
	if _, err := bom.ParseRelease(release); err != nil {
		return "", fmt.Errorf("bundle: 非法 release %q: %w", release, err)
	}
	root := opts.Paths().Artifacts()
	dir := opts.Paths().ArtifactDir(release)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("bundle: release %q 的目标目录 %s 越出物料库 %s", release, dir, root)
	}
	return dir, nil
}

// resolveRelease 解析要检查/查看的 release。
// 优先 --release，其次 cluster.yaml 的生效 BOM，最后物料库里唯一的目录。
func resolveRelease(opts *options.GlobalOptions, flag string) (string, error) {
	if flag != "" {
		if _, err := bom.ParseRelease(flag); err != nil {
			return "", fmt.Errorf("--release 非法: %w", err)
		}
		return flag, nil
	}
	b, err := loadPlan(opts)
	if err != nil {
		return "", err
	}
	if _, exists := opts.ClusterConfigPath(); exists {
		return b.Release, nil
	}
	entries, err := os.ReadDir(opts.Paths().Artifacts())
	if err == nil {
		var names []string
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		switch len(names) {
		case 1:
			return names[0], nil
		case 0:
			// 落到内嵌 BOM：verify 会明确报告物料目录缺失。
		default:
			return "", fmt.Errorf("物料库里有多个 release（%s），请用 --release 或 -f 指定", strings.Join(names, ", "))
		}
	}
	return b.Release, nil
}
