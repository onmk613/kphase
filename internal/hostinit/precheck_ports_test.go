package hostinit

import (
	"slices"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/loadbalancer"
)

// TestHaproxyStatsPortMatchesLoadbalancer 锁定 hostinit 与 loadbalancer 对
// haproxy stats 端口的定义一致（hostinit 不为这个常量引入 loadbalancer 依赖）。
func TestHaproxyStatsPortMatchesLoadbalancer(t *testing.T) {
	if haproxyStatsPort != loadbalancer.LocalProxyStatsPort {
		t.Fatalf("haproxy stats 端口不一致：hostinit=%d loadbalancer=%d", haproxyStatsPort, loadbalancer.LocalProxyStatsPort)
	}
}

// TestPortsForCoversKubeProxyMetricsAndHaproxyStats 固定端口目录补上的两项：
// kube-proxy metrics（kube-proxy 启用时，所有角色）与 haproxy stats（worker 本地代理）。
func TestPortsForCoversKubeProxyMetricsAndHaproxyStats(t *testing.T) {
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
	if !has("w1", constants.ComponentLocalProxy+" stats", haproxyStatsPort) {
		t.Fatal("worker 应检查 haproxy stats 8404")
	}
	if has("m1", constants.ComponentLocalProxy+" stats", haproxyStatsPort) {
		t.Fatal("master 不运行本地代理，不应检查 8404")
	}
	// kube-proxy 关闭时不检查 metrics 端口。
	off := false
	c.Network.KubeProxy.Enabled = &off
	if has("m1", constants.ComponentKubeProxy+" metrics", 10249) {
		t.Fatal("kube-proxy 关闭时不应检查 10249")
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
		{"preHostInit", func(c *clusterconfig.Cluster) { c.Hooks.PreHostInit = []string{"true"} }},
		{"postRuntime", func(c *clusterconfig.Cluster) { c.Hooks.PostRuntime = []string{"true"} }},
		{"postInstall", func(c *clusterconfig.Cluster) { c.Hooks.PostInstall = []string{"true"} }},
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
		c.Network.KubeProxy.Mode = mode
		clusterconfig.SetDefaults(c)
		aHost, _ := c.Cluster.Hosts.FindHost("w1")
		if slices.Contains(RequiredCommandsFor(c, aHost), "nft") {
			t.Errorf("mode=%s 不应要求宿主安装 nft（kube-proxy 在容器内）", mode)
		}
	}
}
