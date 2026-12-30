package bininstall

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
)

// ComponentInstaller 把一个 BOM 组件的全部二进制从已导入的物料目录安装到宿主的
// 运行目录。
//
// 目录约定：
//
//	物料 <Artifacts()>/<materialKey>/<os>-<arch>[-lite]/bin/<category>/<name>
//	  （兼容 <Artifacts()>/<materialKey>/bin/... 的平铺布局，由 artifact.ResolveMaterialDir 解析）
//	运行 <Paths.LocalBin()>/<name>（真实文件，0755；默认 /usr/local/bin）
//
// 不建立版本目录，也不建立软链：已安装文件就是运行时真正执行的那一份，
// 因此 /usr/local/kphase 被删除后，已运行的集群不受影响。
//
// 幂等：目标文件内容与权限与物料一致时不复制。
type ComponentInstaller struct {
	// Paths 解析所有约定路径（生产环境 Root 为空）。
	Paths constants.Paths
	// Release 是 kphase 的发行版本。仅用于错误信息与兼容只设置 Release 的旧调用方；
	// 物料目录优先按 MaterialKey 定位，为空时才回退 Release。
	Release string
	// MaterialKey 是物料身份 key（见 internal/material），物料目录按它定位；
	// 为空时退回 Release（兼容旧调用方）。
	MaterialKey string
	// Report 接收进度消息。
	Report func(string, ...any)
	// BOM 提供组件版本、类别与二进制名。nil 时使用内嵌 BOM。
	BOM *bom.BOM
}

// InstallComponent 安装一个组件的全部二进制，返回是否有文件被真的替换
// （changed=true 时组件必须重启才能用上新文件）。
//
// 它是一次性调用的便捷封装：只需要 changed / error 的调用方不需要自己构造
// ComponentInstaller。仅需要单文件原语时使用 Locate / Matches / Install。
func InstallComponent(ctx context.Context, paths constants.Paths, materialKey string, b *bom.BOM, report func(string, ...any), component string) (bool, error) {
	inst := &ComponentInstaller{Paths: paths, MaterialKey: materialKey, BOM: b, Report: report}
	_, changed, err := inst.Install(ctx, component)
	if err != nil {
		return false, fmt.Errorf("failed to install %s binary: %w", component, err)
	}
	return changed, nil
}

// binaryRef 是一个必须安装的二进制：目标文件名与已校验的物料来源。
type binaryRef struct {
	Name string
	artifact.BinaryRef
}

// material 返回用于定位物料目录的身份：优先 MaterialKey，未设置时退回 Release。
func (b *ComponentInstaller) material() string {
	if b.MaterialKey != "" {
		return b.MaterialKey
	}
	return b.Release
}

func (b *ComponentInstaller) bom() *bom.BOM {
	if b.BOM != nil {
		return b.BOM
	}
	return bom.MustLoad()
}

func (b *ComponentInstaller) report(format string, args ...any) {
	if b.Report != nil {
		b.Report(format, args...)
	}
}

// InstallDir 返回运行二进制的安装目录。
func (b *ComponentInstaller) InstallDir() string { return b.Paths.LocalBin() }

// InstallPath 返回单个二进制的安装路径（/usr/local/bin/<name>）。
func (b *ComponentInstaller) InstallPath(name string) string {
	return filepath.Join(b.InstallDir(), name)
}

// Install 把组件的每个二进制复制到运行目录。
// 返回安装目录，以及是否有任何二进制被真的替换：changed=true 表示运行中的
// 进程还在用旧文件（即使 unit/配置内容一字未变），调用方必须重启组件。
// 重复安装同一内容时是 no-op。
//
// 物料身份为空（MaterialKey 与 Release 都未设置）时显式报错，而不是去扫描一个
// 空目录名：调用方应传入已验证的物料身份。
func (b *ComponentInstaller) Install(ctx context.Context, component string) (dir string, changed bool, err error) {
	material := b.material()
	if material == "" {
		return "", false, fmt.Errorf("material identity is empty: set MaterialKey (or Release) on the component installer")
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	refs, err := b.refs(component, material)
	if err != nil {
		return "", false, err
	}
	dir = b.InstallDir()
	for _, ref := range refs {
		dst := filepath.Join(dir, ref.Name)
		copied, err := Install(ref.BinaryRef, dst)
		if err != nil {
			return dir, changed, fmt.Errorf("failed to install %s: %w. Check that %s is writable and has enough free disk space", dst, err, dir)
		}
		if copied {
			changed = true
			b.report("installed %s (from %s)", dst, ref.Path)
		} else {
			b.report("%s already matches the desired content; skipping copy", dst)
		}
	}
	return dir, changed, nil
}

// Verify 报告已安装的二进制是否与物料一致。
// 物料缺失时返回 (false, nil)：安装阶段会给出带操作指引的错误。
func (b *ComponentInstaller) Verify(_ context.Context, component string) (bool, error) {
	material := b.material()
	if material == "" {
		return false, nil
	}
	refs, err := b.refs(component, material)
	if err != nil {
		return false, nil
	}
	for _, ref := range refs {
		if !Matches(ref.Path, b.InstallPath(ref.Name)) {
			return false, nil
		}
	}
	return true, nil
}

// refs 解析组件的二进制以及它们的来源。
// 优先使用已导入物料里的 meta.json（它记录了每个文件的 sha256 与类别），
// 没有 meta 时退回 BOM 声明的 bin/<category>/<name>。
func (b *ComponentInstaller) refs(component, material string) ([]binaryRef, error) {
	comp, ok := b.bom().Component(component)
	if !ok {
		return nil, fmt.Errorf("component %s is not in the BOM; cannot locate its binaries; check internal/bom/bom.yaml", component)
	}
	if len(comp.Binaries) == 0 {
		return nil, fmt.Errorf("component %s in the BOM declares no binaries (components.%s.binaries is empty); cannot install", component, component)
	}
	dir := artifact.ResolveMaterialDir(b.Paths.Artifacts(), material, runtime.GOOS, runtime.GOARCH)
	m, err := artifact.LoadMetaOptional(dir)
	if err != nil {
		return nil, fmt.Errorf("artifact manifest for material %s is corrupt: %w. Re-import with `kphase bundle load <archive> --overwrite`",
			material, err)
	}

	out := make([]binaryRef, 0, len(comp.Binaries))
	for _, name := range comp.Binaries {
		found, err := Locate(dir, m, Binary{Name: name, Component: component, Category: comp.Category})
		if err != nil {
			var locateErr *LocateError
			if errors.As(err, &locateErr) && locateErr.Stage == StageVerify {
				return nil, fmt.Errorf("component %s binary %s: %w. Re-import with `kphase bundle load <archive> --overwrite`",
					component, name, locateErr.Err)
			}
			return nil, fmt.Errorf("component %s is missing binary %s: %w. Run `kphase bundle load <archive>` first to import the artifacts for material %s",
				component, name, err, material)
		}
		out = append(out, binaryRef{Name: name, BinaryRef: found})
	}
	return out, nil
}
