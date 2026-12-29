package config

import (
	"strings"
	"testing"
)

func kubeVIPTestCluster() *Cluster {
	c := &Cluster{}
	c.Cluster.Hosts = []Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []Role{RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []Role{RoleWorker}},
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	c.ControlPlane.KubeVIP = &KubeVIPSpec{Enabled: true, Address: "10.0.0.100"}
	SetDefaults(c)
	return c
}

func TestKubeVIPDefaultsAndValidation(t *testing.T) {
	c := kubeVIPTestCluster()
	v := c.ControlPlane.KubeVIP
	if v.Interface != KubeVIPInterfaceAuto {
		t.Fatalf("vip defaults = %+v", v)
	}
	if !v.HealthCheckEnabled() || v.HealthCheckPeriodSeconds() != 5 ||
		v.HealthCheckTimeoutSeconds() != 3 || v.HealthCheckFailureThreshold() != 3 {
		t.Fatalf("health check defaults = %+v", v.HealthCheck)
	}
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("合法 kube-vip 配置被拒绝: %v", err)
	}
	if strings.Join(res.Warnings, "\n") != "" {
		t.Logf("unexpected warnings: %v", res.Warnings)
	}
	if got, ok := c.APIEndpoint(6443); !ok || got != "https://10.0.0.100:6443" {
		t.Fatalf("APIEndpoint = (%q, %v)", got, ok)
	}
	if got, ok := c.KubeVIPAddress(); !ok || got != "10.0.0.100" {
		t.Fatalf("KubeVIPAddress = (%q, %v)", got, ok)
	}
}

func TestKubeVIPDisabledIsNotDeployed(t *testing.T) {
	c := kubeVIPTestCluster()
	c.ControlPlane.KubeVIP.Enabled = false
	if c.ControlPlane.KubeVIPEnabled() {
		t.Fatal("kubeVip.enabled=false 时不应部署 kube-vip")
	}
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("关闭 kube-vip 后配置应仍合法: %v", err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "ignored") {
		t.Fatalf("关闭后残留的 vip 设置应提示被忽略: %v", res.Warnings)
	}

	// 关闭时未设置其它 vip 字段，不应产生噪声。
	clean := &Cluster{}
	clean.Cluster.Hosts = []Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []Role{RoleWorker}},
	}
	clean.ControlPlane.Endpoint = "https://vip.example.com:6443"
	clean.ControlPlane.KubeVIP = &KubeVIPSpec{Enabled: false}
	SetDefaults(clean)
	res = Validate(clean)
	if err := res.Err(); err != nil {
		t.Fatalf("外部入口 + vip 关闭应合法: %v", err)
	}
	if strings.Contains(strings.Join(res.Warnings, "\n"), "ignored") {
		t.Fatalf("未配置任何 vip 字段时不应告警: %v", res.Warnings)
	}
}

func TestKubeVIPEndpointValidation(t *testing.T) {
	cases := []struct {
		name string
		set  func(*Cluster)
		want string
	}{
		{"missing endpoint", func(c *Cluster) { c.ControlPlane.Endpoint = "" }, "controlPlane.endpoint"},
		{"missing vip address", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "" }, "kubeVip.address"},
		{"vip address dns", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "vip.example.com" }, "IPv4 literal"},
		{"vip address master", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "10.0.0.1" }, "must not be the address of host"},
		{"vip address worker", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "10.0.0.11" }, "must not be the address of host"},
		{"vip address loopback", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "127.0.0.1" }, "usable unicast"},
		{"vip address broadcast", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "255.255.255.255" }, "usable unicast"},
		{"vip address ipv6", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "fd00::1" }, "IPv4 literal"},
		{"vip address inside podCIDR", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "10.244.0.50" }, "cluster.network.podCIDR"},
		{"vip address inside serviceCIDR", func(c *Cluster) { c.ControlPlane.KubeVIP.Address = "10.96.0.50" }, "cluster.network.serviceCIDR"},
		{"endpoint port mismatch", func(c *Cluster) { c.ControlPlane.Endpoint = "https://10.0.0.100:16443" }, "must equal controlPlane.apiServer.port"},
		{"endpoint missing port", func(c *Cluster) { c.ControlPlane.Endpoint = "https://10.0.0.100" }, "explicit port"},
		{"endpoint http", func(c *Cluster) { c.ControlPlane.Endpoint = "http://10.0.0.100:6443" }, "https"},
		{"endpoint ipv6", func(c *Cluster) { c.ControlPlane.Endpoint = "https://[fd00::1]:6443" }, "IPv6"},
		{"endpoint path", func(c *Cluster) { c.ControlPlane.Endpoint = "https://10.0.0.100:6443/api" }, "path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := kubeVIPTestCluster()
			tc.set(c)
			err := Validate(c).Err()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
	// 入口可以使用与 kubeVip.address 不同的 DNS 名，端口仍必须等于 apiServer.port。
	c := kubeVIPTestCluster()
	c.ControlPlane.Endpoint = "https://api.example.com:6443"
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("VIP DNS 入口应合法: %v", err)
	}
	// endpoint 是 kubelet 使用的入口，不要求与 kubeVip.address 字面一致
	// （例如通过 DNS 或外层解析关联）。
	c = kubeVIPTestCluster()
	c.ControlPlane.Endpoint = "https://10.0.0.101:6443"
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("endpoint 与 kubeVip.address 不同时应保持解耦: %v", err)
	}
	// 带与 apiserver 相同的显式端口同样合法。
	c = kubeVIPTestCluster()
	c.ControlPlane.Endpoint = "https://10.0.0.100:16443"
	c.ControlPlane.APIServer.Port = 16443
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("VIP 端口等于 apiServer.port 时应合法: %v", err)
	}
}

func TestPureWorkerRequiresStableAPIEndpoint(t *testing.T) {
	c := &Cluster{}
	c.Cluster.Hosts = []Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []Role{RoleWorker}},
	}
	SetDefaults(c)
	if err := Validate(c).Err(); err == nil || !strings.Contains(err.Error(), "controlPlane.endpoint") {
		t.Fatalf("纯 worker 缺少 API 入口必须被拒绝: %v", err)
	}
	// 外部 LB/DNS（不启用 kube-vip）同样合法。
	c.ControlPlane.Endpoint = "https://vip.example.com:6443"
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("外部入口配置被拒绝: %v", err)
	}
	// 只有混合 master、没有纯 worker 时不需要入口。
	c2 := &Cluster{}
	c2.Cluster.Hosts = []Host{{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster, RoleWorker}}}
	SetDefaults(c2)
	if err := Validate(c2).Err(); err != nil {
		t.Fatalf("混合 master 无纯 worker 时不应要求 controlPlane.endpoint: %v", err)
	}
}

func TestMultiMasterWorkersRequireStableAPIEndpoint(t *testing.T) {
	c := &Cluster{}
	c.Cluster.Hosts = []Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster, RoleWorker}},
		{Name: "m2", Address: "10.0.0.2", Roles: []Role{RoleMaster, RoleWorker}},
	}
	SetDefaults(c)
	if err := Validate(c).Err(); err == nil || !strings.Contains(err.Error(), "controlPlane.endpoint") {
		t.Fatalf("多 master 且有 worker 角色时必须要求稳定入口: %v", err)
	}
	c.ControlPlane.Endpoint = "https://vip.example.com:6443"
	if err := Validate(c).Err(); err != nil {
		t.Fatalf("配置稳定入口后应合法: %v", err)
	}

	// 纯控制面多 master 不运行 DaemonSet/kubelet，可以回退第一台 master。
	pure := &Cluster{}
	pure.Cluster.Hosts = []Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []Role{RoleMaster}},
	}
	SetDefaults(pure)
	if err := Validate(pure).Err(); err != nil {
		t.Fatalf("纯控制面多 master 不应要求 controlPlane.endpoint: %v", err)
	}
}

func TestKubeVIPEndpointMasterAddressStillWarns(t *testing.T) {
	c := kubeVIPTestCluster()
	c.ControlPlane.Endpoint = "https://10.0.0.1:6443"
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("endpoint 指向 master 仍应合法（仅告警）: %v", err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "not a VIP/DNS") {
		t.Fatalf("kube-vip 模式下 endpoint 指向 master 仍必须告警: %v", res.Warnings)
	}
}

func TestKubeVIPSingleMasterWarnsAndHealthCheckValidates(t *testing.T) {
	c := kubeVIPTestCluster()
	c.Cluster.Hosts = []Host{{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}}}
	res := Validate(c)
	if err := res.Err(); err != nil {
		t.Fatalf("单 master kube-vip 配置应合法: %v", err)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, "single-master") {
		t.Fatalf("单 master 应提示没有故障切换: %v", res.Warnings)
	}

	bad := kubeVIPTestCluster()
	bad.ControlPlane.KubeVIP.HealthCheck.PeriodSeconds = -1
	if err := Validate(bad).Err(); err == nil || !strings.Contains(err.Error(), "periodSeconds") {
		t.Fatalf("负的 healthCheck 周期必须被拒绝: %v", err)
	}
}
