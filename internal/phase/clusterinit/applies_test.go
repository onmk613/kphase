package clusterinit

import (
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
)

func TestAppliesToInitNodeAndInstalledMasters(t *testing.T) {
	_, pc := testContext(t, "m1")
	if !(&Phase{}).Applies(pc) {
		t.Fatal("init 节点必须运行 cluster-init")
	}

	// 已安装 master（node repair）：必须能补回集群级资源，否则半装集群卡在 RBAC。
	_, master := testContext(t, "m2")
	if master.IsInitNode {
		t.Fatal("测试前提错误：m2 不应是 init 节点")
	}
	if !(&Phase{}).Applies(master) {
		t.Fatal("已安装 master 在 repair 时必须运行 cluster-init")
	}

	// clusterID 未知时不能写 kphase-cluster：那会把集群身份写成空值。
	noID := *master
	noID.ClusterID = ""
	if (&Phase{}).Applies(&noID) {
		t.Fatal("clusterID 为空时不应运行 cluster-init（会把集群身份写成空值）")
	}

	// worker 不维护集群级资源。
	worker := *master
	worker.Host = &clusterconfig.Host{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}
	if (&Phase{}).Applies(&worker) {
		t.Fatal("worker 不应运行 cluster-init")
	}
}
