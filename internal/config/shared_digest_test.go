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

	// node.*、hooks 与 worker 条目是每节点自己的，不应改变共享摘要。
	c.Node.Kubelet.ExtraArgs = map[string]string{"max-pods": "50"}
	c.Hooks.PreHostInit = []string{"echo local"}
	c.Cluster.Hosts[2].Labels = map[string]string{"zone": "a"}
	if got, _ := SharedConfigDigest(c); got != shared {
		t.Fatal("节点本地字段不应改变 sharedConfigDigest")
	}
	if got, _ := MasterConfigDigest(c); got != master {
		t.Fatal("节点本地字段不应改变 masterConfigDigest")
	}

	// network 是跨节点共享的，必须改变摘要。
	c.Network.PodCIDR = "10.245.0.0/16"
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
