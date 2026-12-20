package kubelet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// BinaryInstaller 把组件的二进制从已导入的物料目录复制到运行目录。
// 目录约定：
//
//	物料 <ArtifactDir(release)>/bin/<category>/<name>
//	运行 <Paths.LocalBin()>/<name>（真实文件，0755；默认 /usr/local/bin）
//
// 不建立版本目录，也不建立软链：release 是唯一的版本边界，已安装文件就是
// 运行时真正执行的那一份。这样 /usr/local/kphase 被删除后，已运行的集群不受影响。
//
// 幂等：目标文件 sha256 与物料一致时不复制。
type BinaryInstaller struct {
	// Paths 解析所有约定路径（生产环境 Root 为空）。
	Paths constants.Paths
	// Release 是已导入的版本，例如 vX.Y.Z-kp.N。
	Release string
	// Report 接收进度消息。
	Report func(string, ...any)
	// BOM 提供组件版本、类别与二进制名。nil 时使用内嵌 BOM。
	BOM *bom.BOM
}

// InstallComponentChanged 与 InstallComponent 相同，但报告是否有二进制被真的
// 替换（changed=true 时组件必须重启才能用上新文件）。
func InstallComponentChanged(ctx context.Context, paths constants.Paths, release string, b *bom.BOM, report func(string, ...any), component string) (bool, error) {
	inst := &BinaryInstaller{Paths: paths, Release: release, BOM: b, Report: report}
	_, changed, err := inst.Install(ctx, component)
	if err != nil {
		return false, fmt.Errorf("failed to install %s binary: %w", component, err)
	}
	return changed, nil
}

// binaryRef 是一个必须安装的二进制。
type binaryRef struct {
	// Name 是可执行文件名。
	Name string
	// Source 是该二进制在物料里的路径。
	Source string
	// SHA256 是清单记录的摘要（已知时）。
	SHA256 string
}

func (b *BinaryInstaller) bom() *bom.BOM {
	if b.BOM != nil {
		return b.BOM
	}
	return bom.MustLoad()
}

func (b *BinaryInstaller) report(format string, args ...any) {
	if b.Report != nil {
		b.Report(format, args...)
	}
}

// InstallDir 返回运行二进制的安装目录。
func (b *BinaryInstaller) InstallDir() string { return b.Paths.LocalBin() }

// InstallPath 返回单个二进制的安装路径（/usr/local/bin/<name>）。
func (b *BinaryInstaller) InstallPath(name string) string {
	return filepath.Join(b.InstallDir(), name)
}

// Install 把组件的每个二进制复制到运行目录。
// 返回安装目录，以及是否有任何二进制被真的替换：changed=true 表示运行中的
// 进程还在用旧文件，调用方必须重启组件（release 变化时 unit 内容可能一字未变，
// 这是“二进制换了”的唯一信号）。重复安装同一内容时是 no-op。
func (b *BinaryInstaller) Install(ctx context.Context, component string) (dir string, changed bool, err error) {
	if b.Release == "" {
		return "", false, fmt.Errorf("release is empty: cannot locate the artifact directory for release %q; set Release in the phase context", b.Release)
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	refs, err := b.refs(component)
	if err != nil {
		return "", false, err
	}
	dir = b.InstallDir()
	for _, ref := range refs {
		dst := filepath.Join(dir, ref.Name)
		copied, err := b.copyIfChanged(ref, dst)
		if err != nil {
			return dir, changed, err
		}
		if copied {
			changed = true
			b.report("installed %s (from %s)", dst, ref.Source)
		} else {
			b.report("%s already matches the desired content; skipping copy", dst)
		}
	}
	return dir, changed, nil
}

// NewExecRunner 返回当前平台的生产命令执行器（internal/execx）。
// 证书续期等 CLI 路径通过它执行 systemctl；本包自身不再使用。
func NewExecRunner() execx.Runner { return execx.Default() }

// Verify 报告已安装的二进制是否与物料一致。
// 物料缺失时返回 (false, nil)：安装阶段会给出带操作指引的错误。
func (b *BinaryInstaller) Verify(_ context.Context, component string) (bool, error) {
	refs, err := b.refs(component)
	if err != nil {
		return false, nil
	}
	for _, ref := range refs {
		dst := b.InstallPath(ref.Name)
		sum, err := fsutil.SHA256File(dst)
		if err != nil {
			return false, nil
		}
		srcSum, err := fsutil.SHA256File(ref.Source)
		if err != nil {
			return false, nil
		}
		if sum != srcSum {
			return false, nil
		}
		info, err := os.Lstat(dst)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
			return false, nil
		}
	}
	return true, nil
}

// refs 解析组件的二进制以及它们的来源。
// 优先使用已导入物料里的 meta.json（它记录了每个文件的 sha256 与类别），
// 没有 meta 时退回 BOM 声明的 bin/<category>/<name>。
func (b *BinaryInstaller) refs(component string) ([]binaryRef, error) {
	comp, ok := b.bom().Component(component)
	if !ok {
		return nil, fmt.Errorf("component %s is not in the BOM; cannot locate its binaries; check internal/bom/bom.yaml", component)
	}
	if len(comp.Binaries) == 0 {
		return nil, fmt.Errorf("component %s in the BOM declares no binaries (components.%s.binaries is empty); cannot install", component, component)
	}
	dir := b.Paths.ArtifactDir(b.Release)
	m, err := b.meta(dir)
	if err != nil {
		return nil, fmt.Errorf("artifact manifest for release %s is corrupt: %w. Re-import with `kphase bundle load <archive> --overwrite`",
			b.Release, err)
	}

	out := make([]binaryRef, 0, len(comp.Binaries))
	for _, name := range comp.Binaries {
		found, err := artifact.LocateBinary(dir, m, component, name, comp.Category)
		if err != nil {
			return nil, fmt.Errorf("component %s is missing binary %s: %w. Run `kphase bundle load <archive>` first to import the artifacts for release %s",
				component, name, err, b.Release)
		}
		if err := found.Verify(); err != nil {
			return nil, fmt.Errorf("component %s binary %s: %w. Re-import with `kphase bundle load <archive> --overwrite`",
				component, name, err)
		}
		out = append(out, binaryRef{Name: name, Source: found.Path, SHA256: found.SHA256})
	}
	return out, nil
}

// meta 读取物料 meta；不存在时返回 (nil, nil)，损坏时返回错误。
func (b *BinaryInstaller) meta(dir string) (*artifact.Meta, error) {
	return artifact.LoadMetaOptional(dir)
}

// copyIfChanged 在内容或权限不同时把源二进制流式复制到 dst。
func (b *BinaryInstaller) copyIfChanged(ref binaryRef, dst string) (bool, error) {
	srcSum, err := fsutil.SHA256File(ref.Source)
	if err != nil {
		return false, fmt.Errorf("failed to read artifact %s: %w. Rerun `kphase bundle load <archive>`", ref.Source, err)
	}
	if ref.SHA256 != "" && !strings.EqualFold(ref.SHA256, srcSum) {
		return false, fmt.Errorf(
			"contents of artifact %s do not match the meta record (actual %s, expected %s): the artifact is corrupt; re-import it",
			ref.Source, srcSum, ref.SHA256)
	}
	// 目标位置可能是软链；即使内容相同也必须替换成真实文件。
	if info, err := os.Lstat(dst); err == nil && info.Mode()&os.ModeSymlink == 0 {
		if existing, err := fsutil.SHA256File(dst); err == nil && existing == srcSum && info.Mode().Perm() == 0o755 {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, fmt.Errorf("failed to create install directory %s: %w", filepath.Dir(dst), err)
	}
	if err := fsutil.CopyFileStreaming(ref.Source, dst, 0o755); err != nil {
		return false, fmt.Errorf("failed to install %s: %w. Check that %s is writable and has enough free disk space", dst, err, filepath.Dir(dst))
	}
	return true, nil
}
