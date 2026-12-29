package config

import "testing"

func TestEffectiveDataDirsFollowInstalledRoles(t *testing.T) {
	c := DefaultCluster()
	c.Worker.Kubelet.RootDir = "/data/kubelet"
	c.Worker.Runtime.Containerd.Root = "/data/containerd"
	c.ControlPlane.Etcd.Local.DataDir = "/data/etcd"

	masterOnly := c.EffectiveDataDirs([]Role{RoleMaster})
	if masterOnly.KubeletUsed || masterOnly.ContainerdUsed {
		t.Fatalf("pure master 不应使用 worker 数据目录: %+v", masterOnly)
	}
	if !masterOnly.EtcdUsed || masterOnly.EtcdDir != "/data/etcd" {
		t.Fatalf("local etcd master 必须使用 etcd 数据目录: %+v", masterOnly)
	}

	mixed := c.EffectiveDataDirs([]Role{RoleMaster, RoleWorker})
	if !mixed.KubeletUsed || mixed.KubeletDir != "/data/kubelet" ||
		!mixed.ContainerdUsed || mixed.ContainerdDir != "/data/containerd" ||
		!mixed.EtcdUsed || mixed.EtcdDir != "/data/etcd" {
		t.Fatalf("mixed master 应使用全部三类数据目录: %+v", mixed)
	}

	workerOnly := c.EffectiveDataDirs([]Role{RoleWorker})
	if !workerOnly.KubeletUsed || !workerOnly.ContainerdUsed || workerOnly.EtcdUsed {
		t.Fatalf("worker 只应使用 kubelet/containerd 数据目录: %+v", workerOnly)
	}

	if unknown := c.EffectiveDataDirs(nil); unknown.KubeletUsed || unknown.EtcdUsed || unknown.ContainerdUsed {
		t.Fatalf("角色未知时不能把任何数据目录当作已生效: %+v", unknown)
	}
}

func TestEffectiveDataDirsIgnoreLocalEtcdForExternal(t *testing.T) {
	c := externalEtcdCluster()
	c.ControlPlane.Etcd.Local.DataDir = "/home/alice/important"
	used := c.EffectiveDataDirs([]Role{RoleMaster})
	if used.EtcdUsed {
		t.Fatalf("external etcd 下 local.dataDir 不生效: %+v", used)
	}
}
