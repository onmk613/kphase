package kubelet

import (
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// Kubelet systemd unit 的位置与名字（两种部署模式都一样：kubelet 始终由
// systemd 运行，没有静态 Pod 形态）。
const (
	// UnitName 是 kubelet systemd unit 的名字。
	UnitName = constants.ComponentKubelet + ".service"
	// UnitDir 是 systemd unit 文件所在目录。
	UnitDir = "/etc/systemd/system"
	// BinaryName 是 kubelet 可执行文件名。
	BinaryName = constants.ComponentKubelet
	// BinaryInstallPath 是所有组件与脚本使用的稳定路径。
	BinaryInstallPath = constants.DefaultLocalBinDir + "/" + BinaryName
)

// UnitPath 返回 kubelet unit 在本机上的路径（遵循 Paths.Root）。
func UnitPath(paths constants.Paths) string {
	return paths.Resolve(UnitDir + "/" + UnitName)
}

// UnitFile 返回渲染结果中 kubelet unit 的内容。
// 第二个返回值为 false 表示这份渲染结果里没有 kubelet unit（只会出现在注入的
// 注入的 Spec 里）：internal/render 始终渲染 kubelet.service（离线
// 安装没有发行版的 kubelet 包可依赖）。
func UnitFile(spec *render.Spec, paths constants.Paths) ([]byte, bool) {
	if spec == nil {
		return nil, false
	}
	f, ok := spec.Find(UnitPath(paths))
	if !ok {
		return nil, false
	}
	return f.Content, true
}

// DesiredFiles 返回 kubelet 组件拥有的渲染文件。
func DesiredFiles(spec *render.Spec) []render.File {
	if spec == nil {
		return nil
	}
	return spec.FilesOf(constants.ComponentKubelet)
}
