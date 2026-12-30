package hostinit

import (
	"context"
	"slices"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// TestPortsForCoversKubeProxyMetricsAndHealthz 固定端口目录：
// kube-proxy metrics/healthz 只在安装 kubelet 的节点上检查。
func TestPortsForCoversKubeProxyMetricsAndHealthz(t *testing.T) {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	clusterconfig.SetDefaults(c)
	has := func(hostName string, component string, port int) bool {
		host, _ := c.Cluster.Hosts.FindHost(hostName)
		for _, p := range PortsFor(c, host) {
			if p.Component == component && p.Port == port {
				return true
			}
		}
		return false
	}
	if has("m1", constants.ComponentKubeProxy+" metrics", 10249) {
		t.Fatal("纯控制面 master 不安装 kubelet/runtime，不应要求 kube-proxy 的 10249")
	}
	if !has("w1", constants.ComponentKubeProxy+" metrics", 10249) ||
		!has("w1", constants.ComponentKubeProxy+" healthz", constants.KubeProxyHealthzPort) {
		t.Fatal("worker 应检查 kube-proxy 的 10249 metrics 与 10256 healthz")
	}
	// kube-proxy 关闭时不检查 metrics 端口。
	off := false
	c.Cluster.Network.KubeProxy.Enabled = &off
	if has("m1", constants.ComponentKubeProxy+" metrics", 10249) {
		t.Fatal("kube-proxy 关闭时不应检查 10249")
	}
}

// TestPortCatalogAssignsManagedUnits: 每个 socket 端口都必须有代表的托管
// unit，才可能在 init/join 重跑时识别出"上一轮自己启动的服务"。
func TestPortCatalogAssignsManagedUnits(t *testing.T) {
	for _, p := range DefaultPorts() {
		if p.Protocol == "ipip" {
			if p.Unit != "" {
				t.Errorf("%s 不是 socket 端口，不应有托管 unit: %q", describePort(p), p.Unit)
			}
			continue
		}
		if p.Unit == "" {
			t.Errorf("%s 缺少代表的托管 unit", describePort(p))
		}
	}
}

// TestCheckPortsAllowsOwnedPortsOnlyWhenUnitActive: 端口被占用时只豁免
// 对应托管 unit 仍 active 的情况；其他占用仍然是 Fail。
func TestCheckPortsAllowsOwnedPortsOnlyWhenUnitActive(t *testing.T) {
	o := baseOptions()
	checker := o.PortChecker.(*fakePortChecker)
	o.Ports = []PortSpec{{Port: constants.APIServerPort, Protocol: "tcp", Component: constants.ComponentAPIServer, Unit: constants.ComponentAPIServer + ".service"}}
	checker.free[portKey("tcp", constants.APIServerPort)] = false

	o.ActiveUnit = func(_ context.Context, unit string) (bool, error) {
		return unit == constants.ComponentAPIServer+".service", nil
	}
	if got := o.checkPorts(context.Background()); got.Status != Warn {
		t.Fatalf("托管 unit active 时端口占用应只告警: %+v", got)
	}

	o.ActiveUnit = func(context.Context, string) (bool, error) { return false, nil }
	if got := o.checkPorts(context.Background()); got.Status != Fail {
		t.Fatalf("托管 unit 未运行时端口占用必须失败: %+v", got)
	}
}

// TestRequiredCommandsForAddsShForHooks 固定：配置了任意钩子时必需命令包含 sh。
func TestRequiredCommandsForAddsShForHooks(t *testing.T) {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}}
	clusterconfig.SetDefaults(c)
	host, _ := c.Cluster.Hosts.FindHost("w1")
	if slices.Contains(RequiredCommandsFor(c, host), "sh") {
		t.Fatal("没有钩子时不应要求 sh")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*clusterconfig.Cluster)
	}{
		{"preHostInit", func(c *clusterconfig.Cluster) { c.Node.Hooks.PreHostInit = []string{"true"} }},
		{"postRuntime", func(c *clusterconfig.Cluster) { c.Node.Hooks.PostRuntime = []string{"true"} }},
		{"postInstall", func(c *clusterconfig.Cluster) { c.Node.Hooks.PostInstall = []string{"true"} }},
	} {
		c2 := *c
		tc.mutate(&c2)
		if !HasHooks(&c2) || !slices.Contains(RequiredCommandsFor(&c2, host), "sh") {
			t.Errorf("%s 钩子配置后应要求 sh", tc.name)
		}
	}
	if !slices.Contains(RequiredCommandsFor(c, host), "iptables") {
		t.Fatal("worker 应要求 iptables")
	}
	if slices.Contains(RequiredCommandsFor(nil, nil), "sh") {
		t.Fatal("没有集群配置时不应要求 sh")
	}
	for _, mode := range []string{clusterconfig.KubeProxyModeNFTables, clusterconfig.KubeProxyModeIPVS} {
		c := &clusterconfig.Cluster{}
		c.Cluster.Hosts = []clusterconfig.Host{{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}}}
		c.Cluster.Network.KubeProxy.Mode = mode
		clusterconfig.SetDefaults(c)
		aHost, _ := c.Cluster.Hosts.FindHost("w1")
		if slices.Contains(RequiredCommandsFor(c, aHost), "nft") {
			t.Errorf("mode=%s 不应要求宿主安装 nft（kube-proxy 在容器内）", mode)
		}
	}
}

// TestCheckPortsDoesNotExemptPodHostedPort 固定：Pod 托管的端口（kube-proxy
// metrics/healthz、kube-router BGP/healthz）不能因为 kubelet active 就豁免，
// 否则别的进程占着这些端口会被误判成"上一轮自己启动的服务"。
func TestCheckPortsDoesNotExemptPodHostedPort(t *testing.T) {
	o := baseOptions()
	checker := o.PortChecker.(*fakePortChecker)
	o.Ports = []PortSpec{{
		Port: constants.BGPPort, Protocol: "tcp", Component: "kube-router BGP",
		Unit: constants.ComponentKubelet + ".service", PodHosted: true,
	}}
	checker.free[portKey("tcp", constants.BGPPort)] = false
	o.ActiveUnit = func(context.Context, string) (bool, error) { return true, nil }
	if got := o.checkPorts(context.Background()); got.Status != Fail {
		t.Fatalf("Pod 托管端口被占用必须失败: %+v", got)
	}
}
