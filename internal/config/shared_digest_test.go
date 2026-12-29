package config

import "testing"

func digestCluster() *Cluster {
	c := DefaultCluster()
	c.Cluster.Hosts = Hosts{
		{Name: "m1", Address: "10.0.0.11", Roles: []Role{RoleMaster, RoleWorker}},
		{Name: "m2", Address: "10.0.0.12", Roles: []Role{RoleMaster}},
		{Name: "w1", Address: "10.0.0.21", Roles: []Role{RoleWorker}},
	}
	return c
}

func TestSharedDigestCoversOnlySharedFields(t *testing.T) {
	c := digestCluster()
	shared, err := SharedConfigDigest(c)
	if err != nil {
		t.Fatal(err)
	}
	master, err := MasterConfigDigest(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(shared) < 10 || len(master) < 10 {
		t.Fatalf("摘要为空: shared=%q master=%q", shared, master)
	}

	// node.*、node.hooks 与 worker 条目是每节点自己的，不应改变共享摘要。
	c.Worker.Kubelet.ExtraArgs = map[string]string{"max-pods": "50"}
	c.Node.Hooks.PreHostInit = []string{"echo local"}
	c.Cluster.Hosts[2].Labels = map[string]string{"zone": "a"}
	if got, _ := SharedConfigDigest(c); got != shared {
		t.Fatal("节点本地字段不应改变 sharedConfigDigest")
	}
	if got, _ := MasterConfigDigest(c); got != master {
		t.Fatal("节点本地字段不应改变 masterConfigDigest")
	}

	// network 是跨节点共享的，必须改变摘要。
	c.Cluster.Network.PodCIDR = "10.245.0.0/16"
	if got, _ := SharedConfigDigest(c); got == shared {
		t.Fatal("network 变化必须改变 sharedConfigDigest")
	}
	// controlPlane 是 master 内共享、worker 不需要一致的内容。
	c.ControlPlane.APIServer.ExtraArgs = map[string]string{"audit-log-maxage": "1"}
	if got, _ := MasterConfigDigest(c); got == master {
		t.Fatal("controlPlane 变化必须改变 masterConfigDigest")
	}
}

func TestSharedDigestCanonicalizesSetsAndIsStable(t *testing.T) {
	c := digestCluster()
	c.Cluster.Hosts[0].Roles = []Role{RoleWorker, RoleMaster}
	c.Cluster.Hosts[0].Taints = []string{"b=2:NoSchedule", "a=1:NoSchedule"}
	first, err := SharedConfigDigest(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Cluster.Hosts[0].Roles = []Role{RoleMaster, RoleWorker}
	second, _ := SharedConfigDigest(c)
	c.Cluster.Hosts[0].Taints = []string{"a=1:NoSchedule", "b=2:NoSchedule"}
	third, _ := SharedConfigDigest(c)
	if first != second || second != third {
		t.Fatal("role/taint 顺序不应改变摘要")
	}
}

func TestSharedDigestCoversWorkerArtifactOverrides(t *testing.T) {
	base := digestCluster()
	baseDigest, err := SharedConfigDigest(base)
	if err != nil {
		t.Fatal(err)
	}

	// worker.runtime 的本机设置仍是节点本地字段，不进共享摘要。
	local := digestCluster()
	local.Worker.Runtime.Containerd.Root = "/data/containerd"
	local.Worker.Runtime.Containerd.SystemdCgroup = new(false)
	local.Worker.Runtime.Containerd.Registries.Mirrors = map[string][]string{"docker.io": {"https://mirror.example.com"}}
	local.Worker.Kubelet.RootDir = "/data/kubelet"
	local.Node.KernelModules = []string{"overlay"}
	if got, err := SharedConfigDigest(local); err != nil || got != baseDigest {
		t.Fatalf("worker 本地设置不应改变 sharedConfigDigest: got=%s err=%v", got, err)
	}

	// 原 images.* 的 worker 物料覆盖现在写在 worker.runtime 下，仍必须全节点一致。
	changes := map[string]func(*Cluster){
		"containerd.version": func(c *Cluster) { c.Worker.Runtime.Containerd.Version = "v2.4.3" },
		"runc.version":       func(c *Cluster) { c.Worker.Runtime.Runc.Version = "v1.5.3" },
		"cniPlugins.version": func(c *Cluster) { c.Worker.Runtime.CNIPlugins.Version = "v1.9.2" },
		"pause.version":      func(c *Cluster) { c.Worker.Runtime.Pause.Version = "3.10.3" },
		"pause.image":        func(c *Cluster) { c.Worker.Runtime.Pause.Image = "registry.example.com/pause:3.10.3" },
	}
	for name, mutate := range changes {
		t.Run(name, func(t *testing.T) {
			c := digestCluster()
			mutate(c)
			if got, err := SharedConfigDigest(c); err != nil || got == baseDigest {
				t.Fatalf("%s 变化应改变 sharedConfigDigest: got=%s err=%v", name, got, err)
			}
		})
	}
}

func TestDigestsTreatVersionWithAndWithoutVAsEqual(t *testing.T) {
	if err := Validate(DefaultCluster()); !err.OK() {
		t.Fatal("default cluster should be valid")
	}

	sharedEqual := func(name string, set func(c *Cluster, v string)) {
		t.Helper()
		withV := digestCluster()
		set(withV, "v9.8.7")
		withoutV := digestCluster()
		set(withoutV, "9.8.7")
		a, err := SharedConfigDigest(withV)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		b, err := SharedConfigDigest(withoutV)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		if a != b {
			t.Fatalf("%s: without leading v should produce the same shared digest", name)
		}
	}
	sharedEqual("kubernetesVersion", func(c *Cluster, v string) { c.KubernetesVersion = v })
	sharedEqual("kubeRouter.version", func(c *Cluster, v string) { c.Cluster.Network.KubeRouter.Version = v })
	sharedEqual("containerd.version", func(c *Cluster, v string) { c.Worker.Runtime.Containerd.Version = v })
	sharedEqual("runc.version", func(c *Cluster, v string) { c.Worker.Runtime.Runc.Version = v })
	sharedEqual("cniPlugins.version", func(c *Cluster, v string) { c.Worker.Runtime.CNIPlugins.Version = v })
	sharedEqual("pause.version", func(c *Cluster, v string) { c.Worker.Runtime.Pause.Version = v })

	masterEqual := func(name string, set func(c *Cluster, v string)) {
		t.Helper()
		withV := digestCluster()
		set(withV, "v9.8.7")
		withoutV := digestCluster()
		set(withoutV, "9.8.7")
		a, err := MasterConfigDigest(withV)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		b, err := MasterConfigDigest(withoutV)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		if a != b {
			t.Fatalf("%s: without leading v should produce the same master digest", name)
		}
	}
	masterEqual("etcd.local.version", func(c *Cluster, v string) { c.ControlPlane.Etcd.Local.Version = v })
	masterEqual("kubeVip.version", func(c *Cluster, v string) {
		if c.ControlPlane.KubeVIP == nil {
			c.ControlPlane.KubeVIP = &KubeVIPSpec{}
		}
		c.ControlPlane.KubeVIP.Version = v
	})
	masterEqual("coredns.version", func(c *Cluster, v string) { c.Addons.CoreDNS.Version = v })
}

func TestMasterDigestIgnoresDisabledAndIgnoredControlPlaneFields(t *testing.T) {
	base := digestCluster()
	baseDigest, err := MasterConfigDigest(base)
	if err != nil {
		t.Fatal(err)
	}

	// 不写 kubeVip 与 enabled:false 语义相同，禁用后的残留字段不生效。
	disabled := digestCluster()
	disabled.ControlPlane.KubeVIP = &KubeVIPSpec{
		Enabled: false, Address: "10.0.0.100", Version: "v1.3.3",
		ExtraArgs: map[string]string{"prometheusHTTPServer": "127.0.0.1:2112"},
	}
	if got, err := MasterConfigDigest(disabled); err != nil || got != baseDigest {
		t.Fatalf("disabled kubeVip 应与未配置等价: got=%s err=%v", got, err)
	}

	// external etcd 下 local.* 被忽略，不能进入摘要造成假漂移。
	external := externalEtcdCluster()
	external.ControlPlane.Etcd.Local.DataDir = "/data/old-etcd"
	external.ControlPlane.Etcd.Local.Version = "v3.5.0"
	externalDigest, err := MasterConfigDigest(external)
	if err != nil {
		t.Fatal(err)
	}
	externalOther := externalEtcdCluster()
	externalOther.ControlPlane.Etcd.Local = LocalEtcdSpec{}
	if got, err := MasterConfigDigest(externalOther); err != nil || got != externalDigest {
		t.Fatalf("external etcd 下 local 残留字段不应改变摘要: got=%s err=%v", got, err)
	}
}

func TestSharedDigestIgnoresDisabledNetworkFields(t *testing.T) {
	base := digestCluster()
	baseDigest, err := SharedConfigDigest(base)
	if err != nil {
		t.Fatal(err)
	}

	explicitTrue := digestCluster()
	explicitTrue.Cluster.Network.KubeRouter.Enabled = new(true)
	explicitTrue.Cluster.Network.KubeProxy.Enabled = new(true)
	if got, err := SharedConfigDigest(explicitTrue); err != nil || got != baseDigest {
		t.Fatalf("显式 enabled:true 应与默认等价: got=%s err=%v", got, err)
	}

	disabled := digestCluster()
	disabled.Cluster.Network.KubeRouter.Enabled = new(false)
	disabled.Cluster.Network.KubeRouter.Version = "v2.9.0"
	disabled.Cluster.Network.KubeRouter.MTU = 9000
	disabled.Cluster.Network.KubeRouter.ExtraArgs = map[string]string{"run-router": "true"}
	disabled.Cluster.Network.KubeProxy.Enabled = new(false)
	disabled.Cluster.Network.KubeProxy.Mode = KubeProxyModeIPTables
	disabled.Cluster.Network.KubeProxy.Image = "registry.example.com/kube-proxy:v1.0.0"
	disabledOther := digestCluster()
	disabledOther.Cluster.Network.KubeRouter = KubeRouterSpec{Enabled: new(false)}
	disabledOther.Cluster.Network.KubeProxy = KubeProxySpec{Enabled: new(false)}
	a, errA := SharedConfigDigest(disabled)
	b, errB := SharedConfigDigest(disabledOther)
	if errA != nil || errB != nil || a != b {
		t.Fatalf("禁用的网络组件残留字段不应改变摘要: a=%s(%v) b=%s(%v)", a, errA, b, errB)
	}
}
