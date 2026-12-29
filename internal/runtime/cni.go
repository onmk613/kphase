package runtime

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bininstall"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// installCNIPlugins 把 BOM 声明的 CNI 插件安装到 /opt/cni/bin。
// 与运行时模式无关；先整体检查缺失项，再逐个复制。
func installCNIPlugins(opts Options) error {
	// 离线渲染可能没有 BOM。
	if opts.BOM == nil {
		return nil
	}
	report := opts.reporter()
	names := CNIPlugins(opts.BOM)
	if len(names) == 0 {
		return fmt.Errorf("BOM does not declare cni-plugins binaries; cannot install CNI plugins")
	}
	cniBin := opts.Paths.CNIBin()
	var missing []string
	for _, name := range names {
		src := filepath.Join(opts.artifactDir(), artifact.DirBin, bom.CategoryCNI, name)
		if !fsutil.FileExists(src) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("offline artifacts are missing CNI plugins %s (BOM declares %d): confirm the artifacts and this host's kphase use the same release",
			strings.Join(missing, ", "), len(names))
	}
	for _, name := range names {
		ref, err := locateBinary(opts.artifactDir(), Binary{
			Name: name, Component: "cni-plugins", Category: bom.CategoryCNI,
			Version: opts.BOM.ComponentVersion("cni-plugins"),
		})
		if err != nil {
			return fmt.Errorf("failed to validate CNI plugin %s: %w", name, err)
		}
		if _, err := bininstall.Install(ref, filepath.Join(cniBin, name)); err != nil {
			return fmt.Errorf("failed to install CNI plugin %s: %w", name, err)
		}
	}
	report.Debugf("installed CNI plugins to %s", cniBin)
	return nil
}
