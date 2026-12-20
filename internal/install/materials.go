package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/onmk613/kphase/internal/artifact"
)

// verifyMaterials 校验已导入物料的 meta 与本次生效 BOM 一致。
//
// release 只是版本边界，不是内容身份：同一个 release 允许被重新打包（文档明确
// 允许），节点却仍按自己的 cluster.yaml + 内嵌 BOM 渲染版本/镜像。如果不校验，
// 会出现“物料是 A、渲染引用是 B”的静默漂移（气隙环境下通常到 Pod 拉镜像
// 或组件版本不符才暴露）。这里在 install/join/repair 开始前 fail-closed。
func verifyMaterials(opts *Options) error {
	if opts == nil || opts.BOM == nil || opts.Paths.ArtifactDir(opts.Release) == "" {
		return nil
	}
	dir := opts.Paths.ArtifactDir(opts.Release)
	metaPath := filepath.Join(dir, artifact.MetaName)
	meta, err := artifact.LoadMetaFile(metaPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // 手工物料/无 meta：由后续 bindir 的缺失错误给出指引
		}
		return fmt.Errorf("failed to read artifact manifest %s: %w", metaPath, err)
	}
	if meta.Release != "" && opts.Release != "" && meta.Release != opts.Release {
		return fmt.Errorf("artifact release is %s, but this machine expects %s: rerun bundle load or fix the configuration", meta.Release, opts.Release)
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
