package config

import (
	"strings"
	"testing"
)

// TestValidateWarnsLocalProxyTopology 固定“多 master + 纯 worker + 无外部入口”的
// 拓扑耦合提示：worker 走 local-proxy 时，master 变更必须显式 repair。
func TestValidateWarnsLocalProxyTopology(t *testing.T) {
	c := DefaultCluster()
	c.Cluster.Hosts = append(c.Cluster.Hosts, Host{
		Name: "m2", Address: "10.0.0.12", Roles: []Role{RoleMaster},
	})
	c.Cluster.Hosts = append(c.Cluster.Hosts, Host{
		Name: "w1", Address: "10.0.0.21", Roles: []Role{RoleWorker},
	})
	SetDefaults(c)
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("配置应合法: %v", err)
	}
	if !warningsContain(res.Advisories, "local-proxy") {
		t.Fatalf("缺少 local-proxy 拓扑提示: %v", res.Advisories)
	}
	if warningsContain(res.Warnings, "local-proxy") {
		t.Fatalf("拓扑提示不应进入每次 cluster 加载都会打印的 Warnings: %v", res.Warnings)
	}
	data, err := MarshalCluster(c)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCluster(data)
	if err != nil {
		t.Fatal(err)
	}
	if warningsContain(loaded.Warnings, "local-proxy") {
		t.Fatalf("LoadCluster 不应把拓扑提示塞到每次 init/join 都会打印的 Warnings: %v", loaded.Warnings)
	}

	// 配置 externalEndpoints 后 worker 不再需要 master 列表，提示应消失。
	c.ControlPlane.ExternalEndpoints = []string{"k8s.example.com:6443"}
	SetDefaults(c)
	res = Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("配置应合法: %v", err)
	}
	if warningsContain(res.Advisories, "local-proxy") {
		t.Fatalf("externalEndpoints 下不应再提示 local-proxy: %v", res.Advisories)
	}
}

func warningsContain(warnings []string, sub string) bool {
	for _, w := range warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// TestValidateWarnsSingleMasterEndpointIsMasterAddress 固定单 master 把
// externalEndpoints 写成自身地址的场景：配置合法，但必须提示这等于关闭
// worker 的 local-proxy，且以后增加 master 也不会因此获得 API 故障切换。
func TestValidateWarnsSingleMasterEndpointIsMasterAddress(t *testing.T) {
	c := DefaultCluster()
	c.Cluster.Hosts = append(c.Cluster.Hosts, Host{
		Name: "w1", Address: "10.0.0.21", Roles: []Role{RoleWorker},
	})
	c.ControlPlane.ExternalEndpoints = []string{c.Cluster.Hosts[0].Address + ":6443"}
	SetDefaults(c)

	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("配置应合法（只告警）: %v", err)
	}
	if !warningsContain(res.Warnings, "only master's address") ||
		!warningsContain(res.Warnings, "not a VIP/DNS") {
		t.Fatalf("缺少单 master endpoint 告警: %v", res.Warnings)
	}
	if !warningsContain(res.Warnings, "local-proxy") ||
		!warningsContain(res.Warnings, "adding more masters later will not add API failover") {
		t.Fatalf("告警应说明 haproxy 与后续扩容影响: %v", res.Warnings)
	}
	if c.ControlPlane.LocalProxyEnabled() {
		t.Fatal("配置 externalEndpoints 后 LocalProxyEnabled 应为 false")
	}
}
