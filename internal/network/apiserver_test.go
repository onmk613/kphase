package network

import (
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/render"
)

func testAPIServerContext() *render.Context {
	c := &clusterconfig.Cluster{}
	c.Cluster.Hosts = []clusterconfig.Host{
		{Name: "m1", Address: "10.0.0.1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}},
		{Name: "w1", Address: "10.0.0.11", Roles: []clusterconfig.Role{clusterconfig.RoleWorker}},
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	clusterconfig.SetDefaults(c)
	host, _ := c.Cluster.Hosts.FindHost("w1")
	return &render.Context{Cluster: c, Host: host, BOM: bom.MustLoad()}
}

func TestDaemonSetAPIServerUsesConfiguredEndpoint(t *testing.T) {
	c := testAPIServerContext()
	c.Cluster.ControlPlane.Endpoint = "https://vip.example.com:6443"
	if got := daemonSetAPIServer(c); got != "https://vip.example.com:6443" {
		t.Fatalf("server = %q，应使用 controlPlane.endpoint", got)
	}
}

func TestDaemonSetAPIServerFallsBackToFirstMaster(t *testing.T) {
	c := testAPIServerContext()
	c.Cluster.ControlPlane.Endpoint = ""
	if got := daemonSetAPIServer(c); got != "https://10.0.0.1:6443" {
		t.Fatalf("server = %q，期望回退到第一台 master", got)
	}
}

// TestDaemonSetDNSPolicyForHostnameEndpoint 固定 P1-3：controlPlane.endpoint
// 用主机名时，hostNetwork 的 kube-router/kube-proxy 不能依赖尚未部署的
// CoreDNS（ClusterFirstWithHostNet）。DNS 必须走宿主解析；IP endpoint 保持原策略。
func TestDaemonSetDNSPolicyForHostnameEndpoint(t *testing.T) {
	c := testAPIServerContext()
	c.Cluster.ControlPlane.Endpoint = "https://vip.example.com:6443"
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

	ip := testAPIServerContext()
	ip.Cluster.ControlPlane.Endpoint = "https://10.0.0.100:6443"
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

// TestDaemonSetAPIServerUsesConfiguredPort 固定 DaemonSet kubeconfig 原样使用
// controlPlane.endpoint 中的端口。
func TestDaemonSetAPIServerUsesConfiguredPort(t *testing.T) {
	c := testAPIServerContext()
	c.Cluster.ControlPlane.APIServer.Port = 16443
	c.Cluster.ControlPlane.Endpoint = "https://10.0.0.100:16443"
	if got := daemonSetAPIServer(c); got != "https://10.0.0.100:16443" {
		t.Fatalf("显式端口应保留: %q", got)
	}
}
