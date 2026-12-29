package config

import (
	"strings"

	"github.com/onmk613/kphase/internal/constants"
)

// KubeletRootDir 返回 kubelet 数据目录。
func (c *Cluster) KubeletRootDir() string {
	if c != nil {
		if dir := strings.TrimSpace(c.Worker.Kubelet.RootDir); dir != "" {
			return dir
		}
	}
	return constants.KubeletDir
}

// EtcdDataDir 返回 etcd 数据目录。
func (c *Cluster) EtcdDataDir() string {
	if c != nil {
		if dir := strings.TrimSpace(c.ControlPlane.Etcd.Local.DataDir); dir != "" {
			return dir
		}
	}
	return constants.EtcdDataDir
}

// WithDataDirs 把集群数据目录写入 Paths。
func (c *Cluster) WithDataDirs(paths constants.Paths) constants.Paths {
	if c == nil {
		return paths
	}
	return paths.WithDataDirs(c.KubeletRootDir(), c.EtcdDataDir())
}

// DataDirUsage 是本机按“实际生效的角色与 etcd 模式”得到的清理范围。
// 普通 WithDataDirs 只描述配置里写下的路径；被忽略的分支仍可能在配置里
// 残留，reset 绝不能把它们当成删除目标。
type DataDirUsage struct {
	KubeletDir     string
	KubeletUsed    bool
	EtcdDir        string
	EtcdUsed       bool
	ContainerdDir  string
	ContainerdUsed bool
}

// EffectiveDataDirs 返回给定角色下真正会被 kphase 使用的数据目录。
//   - kubelet / containerd 只在带 worker 角色的节点上使用；
//   - 本地 etcd 只在 master 且未配置 external etcd 时使用。
//
// roles 应是本机实际安装记录（node.yaml）或身份解析得到的角色；传入 nil
// 表示“不知道本机角色”，调用方必须保守处理，不能据此删目录。
func (c *Cluster) EffectiveDataDirs(roles []Role) DataDirUsage {
	if c == nil {
		return DataDirUsage{}
	}
	worker, master := false, false
	for _, role := range roles {
		switch role {
		case RoleWorker:
			worker = true
		case RoleMaster:
			master = true
		}
	}
	var out DataDirUsage
	if worker {
		out.KubeletDir = c.KubeletRootDir()
		out.KubeletUsed = true
		out.ContainerdDir = strings.TrimSpace(c.Worker.Runtime.Containerd.Root)
		if out.ContainerdDir == "" {
			out.ContainerdDir = "/var/lib/containerd"
		}
		out.ContainerdUsed = true
	}
	if master && !c.ControlPlane.Etcd.IsExternal() {
		out.EtcdDir = c.EtcdDataDir()
		out.EtcdUsed = true
	}
	return out
}
