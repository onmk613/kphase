// Package bininstall 负责把离线物料中的宿主二进制安装到运行目录，分为两层：
//
//   - Locate / Matches / Install：单个二进制的底层原语，只依赖 artifact 与
//     文件系统，供 runtime 的 containerd/CNI 等其他安装布局直接复用；
//   - ComponentInstaller / InstallComponent：按 BOM 组件解析物料目录与二进制
//     清单，批量安装到 Paths.LocalBin()，供 kubelet / etcd / control-plane /
//     kube-vip 等 phase 使用。
//
// 本包不依赖任何具体调用方，也不依赖 phase / install / cli。
package bininstall

import (
	"fmt"
	"os"
	"strings"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// Mode 是安装后二进制的权限契约（不继承物料文件的权限位）。
const Mode os.FileMode = 0o755

// Binary 描述物料里要定位的一个二进制。
type Binary struct {
	// Name 是可执行文件名。
	Name string
	// Component 是 BOM 组件名。
	Component string
	// Category 是 BOM 类别，即物料 bin/<category>/<name> 的一级目录。
	Category string
}

// Stage 标识 Locate 失败的环节。
type Stage int

const (
	// StageLocate 表示物料里找不到该二进制。
	StageLocate Stage = iota + 1
	// StageVerify 表示找到的源文件与 meta 记录不一致。
	StageVerify
)

// LocateError 记录 Locate 的失败环节，调用方按 Stage 给出各自的操作指引。
// Unwrap 让底层 artifact 错误可被 errors.Is/As 检查。
type LocateError struct {
	Stage Stage
	Err   error
}

// Error 实现 error。
func (e *LocateError) Error() string { return e.Err.Error() }

// Unwrap 返回底层 artifact 错误。
func (e *LocateError) Unwrap() error { return e.Err }

// Locate 按 meta（nil 表示物料没有 meta.json）定位 b 并校验源文件。
// 调用方应先用 artifact.LoadMetaOptional 读取 meta，以便把“清单损坏”
// 与“文件缺失/摘要不符”分开报错。
func Locate(root string, m *artifact.Meta, b Binary) (artifact.BinaryRef, error) {
	ref, err := artifact.LocateBinary(root, m, b.Component, b.Name, b.Category)
	if err != nil {
		return artifact.BinaryRef{}, &LocateError{Stage: StageLocate, Err: err}
	}
	if err := ref.Verify(); err != nil {
		return artifact.BinaryRef{}, &LocateError{Stage: StageVerify, Err: err}
	}
	return ref, nil
}

// Matches 报告 dst 是否已经是 src 的合格安装：dst 必须是普通文件（不跟随
// 软链）、权限恰为 Mode、大小与 sha256 都与 src 一致。源文件按 Stat 判断，
// 指向普通文件的软链与 artifact.LocateBinary 的口径一致。
func Matches(src, dst string) bool {
	si, err := os.Stat(src)
	if err != nil || !si.Mode().IsRegular() {
		return false
	}
	di, err := os.Lstat(dst)
	if err != nil || !di.Mode().IsRegular() || di.Mode().Perm() != Mode || di.Size() != si.Size() {
		return false
	}
	sh, err := fsutil.SHA256File(src)
	if err != nil {
		return false
	}
	dh, err := fsutil.SHA256File(dst)
	if err != nil {
		return false
	}
	return sh == dh
}

// Install 把已定位的 ref 安装到 dst：先按 meta 摘要再校验一次来源，再用
// Matches 判断是否需要落盘；只有内容或权限不同、目标为软链/缺失时才走
// fsutil.CopyFileStreaming 流式原子写入。返回目标是否真的被替换。
func Install(ref artifact.BinaryRef, dst string) (bool, error) {
	info, err := os.Stat(ref.Path)
	if err != nil {
		return false, fmt.Errorf("failed to read artifact %s: %w", ref.Path, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("artifact %s is not a regular file", ref.Path)
	}
	if ref.SHA256 != "" {
		sum, err := fsutil.SHA256File(ref.Path)
		if err != nil {
			return false, fmt.Errorf("failed to read artifact %s: %w", ref.Path, err)
		}
		if !strings.EqualFold(ref.SHA256, sum) {
			return false, fmt.Errorf("contents of artifact %s do not match the meta record (actual %s, expected %s): the artifact is corrupt; re-import it",
				ref.Path, sum, ref.SHA256)
		}
	}
	if Matches(ref.Path, dst) {
		return false, nil
	}
	if err := fsutil.CopyFileStreaming(ref.Path, dst, Mode); err != nil {
		return false, fmt.Errorf("failed to write %s: %w", dst, err)
	}
	return true, nil
}
