package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/onmk613/kphase/internal/artifact"
)

// verifyMaterials 校验已导入物料的 meta 与本次生效 BOM 一致。
//
// release 只是版本边界，不是内容身份：同一个 release 允许被重新打包（文档明确
// 允许），节点却仍按自己的 cluster.yaml + 内嵌 BOM 渲染版本/镜像。如果不校验，
// 会出现“物料是 A、渲染引用是 B”的静默漂移（气隙环境下通常到 Pod 拉镜像
// 或组件版本不符才暴露）。这里在 install/join/repair 开始前 fail-closed。
func verifyMaterials(opts *Options) error {
	if opts == nil || opts.BOM == nil || opts.MaterialKey == "" || opts.Paths.Artifacts() == "" {
		return nil
	}
	dir := artifact.ResolveMaterialDir(opts.Paths.Artifacts(), opts.MaterialKey, runtime.GOOS, runtime.GOARCH)
	metaPath := filepath.Join(dir, artifact.MetaName)
	meta, err := artifact.LoadMetaFile(metaPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // 手工物料/无 meta：由后续 bindir 的缺失错误给出指引
		}
		return fmt.Errorf("failed to read artifact manifest %s: %w", metaPath, err)
	}
	// 物料身份只看 material key（默认物料线或站点物料哈希），不看打出它的
	// kphase release：同一物料线的任意修订共享同一份物料。
	if meta.Material() != opts.MaterialKey {
		return fmt.Errorf("artifact material is %s, but this machine expects %s: rerun bundle load for the current configuration (or fix cluster.yaml)", meta.Material(), opts.MaterialKey)
	}
	if meta.Kubernetes != "" && opts.BOM.Kubernetes != "" && meta.Kubernetes != opts.BOM.Kubernetes {
		return fmt.Errorf("artifact Kubernetes version is %s, but the active BOM is %s: the pack does not match the node configuration; "+
			"repack/load according to the node's cluster.yaml (or fix kubernetesVersion)", meta.Kubernetes, opts.BOM.Kubernetes)
	}
	if len(meta.Components) > 0 {
		versions := make(map[string]string, len(meta.Components))
		for _, c := range meta.Components {
			versions[c.Name] = c.Version
		}
		for _, name := range opts.BOM.Names() {
			want := opts.BOM.ComponentVersion(name)
			got, ok := versions[name]
			if !ok || want == "" {
				continue
			}
			if got != want {
				return fmt.Errorf("artifact component %s version is %s, but the active BOM is %s: the pack does not match the node configuration; "+
					"repack/load according to the node's cluster.yaml", name, got, want)
			}
		}
	}
	if len(meta.Images) > 0 {
		have := make(map[string]bool, len(meta.Images))
		for _, img := range meta.Images {
			have[img.Reference] = true
		}
		for _, img := range opts.BOM.Images() {
			if !have[img.Reference()] {
				return fmt.Errorf("artifacts are missing image %s from the active BOM: repack/load with --images", img.Reference())
			}
		}
	}
	return nil
}
