package bundle

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/material"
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
		return "", fmt.Errorf("only one architecture is supported at a time (%s); run once per --arch", strings.Join(arches, ", "))
	}
	arch := arches[0]
	if b == nil || !b.SupportsArch(arch) {
		supported := ""
		if b != nil {
			supported = strings.Join(b.Arch, ", ")
		}
		return "", fmt.Errorf("architecture %q is not in the BOM's arch list (%s)", arch, supported)
	}
	return arch, nil
}

// materialDir 返回某个物料身份（见 internal/material）的物料目录。
// 物料 key 会成为目录名：即使调用方绕过 BOM/meta 校验，也必须先证明它是
// 合法物料 key，并且最终路径确实位于 artifacts 根目录之内。
func materialDir(opts *options.GlobalOptions, key string) (string, error) {
	if err := material.ValidateKey(key); err != nil {
		return "", fmt.Errorf("bundle: %w", err)
	}
	root := opts.Paths().Artifacts()
	dir := opts.Paths().ArtifactDir(key)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("bundle: material %q target directory %s escapes the artifact store %s", key, dir, root)
	}
	return dir, nil
}

// materialVariantDir 返回某个物料变体的落盘目录：
// <artifacts>/<materialKey>/<os>-<arch>[-lite]。
func materialVariantDir(opts *options.GlobalOptions, key, osName, arch string, images bool) (string, error) {
	root, err := materialDir(opts, key)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, artifact.VariantDirName(osName, arch, images))
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if absDir != absRoot && !strings.HasPrefix(absDir, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("bundle: material %q variant directory %s escapes %s", key, dir, root)
	}
	return dir, nil
}

// resolveMaterialDir 定位本机平台上某个物料已导入的目录（完整包优先，其次轻量包）。
func resolveMaterialDir(opts *options.GlobalOptions, key string) (string, error) {
	if _, err := materialDir(opts, key); err != nil {
		return "", err
	}
	return artifact.ResolveMaterialDir(opts.Paths().Artifacts(), key, runtime.GOOS, runtime.GOARCH), nil
}

// resolveRelease 解析要检查/查看的物料身份 key。
// --release 既可传物料 key（v<k8s>-kp.<N> 或 v<k8s>-x-<hash>），也可传完整
// release（取它的物料线 v<k8s>-kp.<N>）。没有 flag 时：有 cluster.yaml 按
// 生效 BOM 计算物料 key，否则取物料库里唯一的目录。
func resolveRelease(opts *options.GlobalOptions, flag string) (string, error) {
	if flag != "" {
		if material.ValidateKey(flag) == nil {
			return flag, nil
		}
		rel, err := bom.ParseRelease(flag)
		if err != nil {
			return "", fmt.Errorf("invalid --release (expected a material key like v1.37.4-kp.1 or v1.37.4-x-<hash>, or a release like v1.37.4-kp.1.2): %w", err)
		}
		if rel.Patch == 0 {
			return "", fmt.Errorf("invalid --release %q: not a kphase release", flag)
		}
		return rel.MaterialLine(), nil
	}
	b, err := loadPlan(opts)
	if err != nil {
		return "", err
	}
	if _, exists := opts.ClusterConfigPath(); exists {
		return material.KeyForNode(b)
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
			return "", fmt.Errorf("multiple materials in the artifact store (%s); specify one with --release or -f", strings.Join(names, ", "))
		}
	}
	return material.KeyForNode(b)
}
