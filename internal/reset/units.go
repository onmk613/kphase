package reset

import (
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/safepath"
)

// 运行时与组件的固定路径。
const (
	// RuntimeUnitName 是 kphase 托管 containerd 的 unit 名。
	RuntimeUnitName = "containerd.service"
	// SystemdUnitDir 是 systemd unit 文件目录。
	SystemdUnitDir = "/etc/systemd/system"
)

// ControlPlaneUnits 是第 2 步需要停止并禁用的控制面 unit。
// kubelet 不在这里：第 3 步单独处理它（先停 kubelet，再停 Pod）。
var ControlPlaneUnits = []string{
	constants.ComponentKubeVIP + ".service",
	constants.ComponentEtcd + ".service",
	constants.ComponentAPIServer + ".service",
	constants.ComponentControllerManager + ".service",
	constants.ComponentScheduler + ".service",
}

// ComponentUnits 是全部 kphase 托管的 systemd unit（第 4 步删除 unit 文件）。
var ComponentUnits = append(append([]string{}, ControlPlaneUnits...),
	constants.ComponentKubelet+".service",
)

// unitFilePath 返回 unit 在本机（含路径前缀）的路径。
// unit 名会拼成路径并被 RemoveAll：先用 safepath 校验逻辑路径（必须在 /etc/systemd/system 之下且
// 文件名是合法 unit 名），再做路径前缀重定位；守卫只认生产路径，不受 Root 影响。
func unitFilePath(paths constants.Paths, unit string) (string, error) {
	logical := SystemdUnitDir + "/" + unit
	if err := safepath.AssertUnitPath(logical); err != nil {
		return "", err
	}
	return paths.Resolve(logical), nil
}
