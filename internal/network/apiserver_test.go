package network

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/render"
)

func testAPIServerContext(localProxy bool) *render.Context {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	if !localProxy {
		c.ControlPlane.ExternalEndpoints = []string{"10.0.0.100:6443"}
	}
	clusterconfig.SetDefaults(c)
	host, _ := c.Cluster.Hosts.FindHost("w1")
	return &render.Context{Cluster: c, Host: host, BOM: bom.MustLoad()}
}

func TestDaemonSetAPIServerHonorsLocalProxySwitch(t *testing.T) {
	if got := daemonSetAPIServer(testAPIServerContext(true)); got != "https://127.0.0.1:6443" {
		t.Fatalf("localProxy=true server = %q", got)
	}
	if got := daemonSetAPIServer(testAPIServerContext(false)); got != "https://10.0.0.100:6443" {
		t.Fatalf("localProxy=false server = %q，应使用外部 LB 地址", got)
	}
}

func TestDaemonSetAPIServerUsesExternalEndpoints(t *testing.T) {
	c := testAPIServerContext(true) // localProxy 默认启用，但 externalEndpoints 应覆盖它
	c.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:6443"}
	if got := daemonSetAPIServer(c); got != "https://vip.example.com:6443" {
		t.Fatalf("server = %q，应使用 externalEndpoints", got)
	}
}

// TestDaemonSetDNSPolicyForHostnameExternalEndpoint 固定 P1-3：externalEndpoints
// 用主机名时，hostNetwork 的 kube-router/kube-proxy 不能依赖尚未部署的
// CoreDNS（ClusterFirstWithHostNet）。DNS 必须走宿主解析；IP endpoint 保持原策略。
func TestDaemonSetDNSPolicyForHostnameExternalEndpoint(t *testing.T) {
	c := testAPIServerContext(false)
	c.Cluster.ControlPlane.ExternalEndpoints = []string{"vip.example.com:6443"}
	plan, err := Build(c)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	checked := 0
	for _, o := range plan.Objects {
		if o.Kind() != "DaemonSet" {
			continue
		}
		data, err := o.Data()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "dnsPolicy: Default") {
			t.Errorf("%s 解析主机名端点时应使用宿主 DNS（dnsPolicy=Default）：\n%s", o.Name(), data)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("没有找到 DaemonSet")
	}

	ip := testAPIServerContext(false)
	ip.Cluster.ControlPlane.ExternalEndpoints = []string{"10.0.0.100:6443"}
	plan, err = Build(ip)
	if err != nil {
		t.Fatalf("Build(IP): %v", err)
	}
	for _, o := range plan.Objects {
		if o.Kind() != "DaemonSet" {
			continue
		}
		data, _ := o.Data()
		if !strings.Contains(string(data), "dnsPolicy: ClusterFirstWithHostNet") {
			t.Errorf("IP 端点应保持 ClusterFirstWithHostNet：\n%s", data)
		}
	}
}

// TestDaemonSetAPIServerFollowsConfiguredPort 固定 DaemonSet kubeconfig 使用
// controlPlane.apiServer.port；local-proxy 与 apiserver 同端口。
func TestDaemonSetAPIServerFollowsConfiguredPort(t *testing.T) {
	c := testAPIServerContext(true)
	c.Cluster.ControlPlane.APIServer.Port = 16443
	if got := daemonSetAPIServer(c); got != "https://127.0.0.1:16443" {
		t.Fatalf("localProxy server = %q, want https://127.0.0.1:16443", got)
	}

	noProxy := testAPIServerContext(false)
	noProxy.Cluster.ControlPlane.APIServer.Port = 16443
	noProxy.Cluster.ControlPlane.ExternalEndpoints = []string{"10.0.0.100"}
	if got := daemonSetAPIServer(noProxy); got != "https://10.0.0.100:16443" {
		t.Fatalf("external endpoint 未补配置端口: %q", got)
	}
}
