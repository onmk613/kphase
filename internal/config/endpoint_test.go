package config

import "testing"

func TestNormalizeEndpoint(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"10.0.0.1", "https://10.0.0.1:6443", true},
		{"10.0.0.1:8443", "https://10.0.0.1:8443", true},
		{"https://10.0.0.1", "https://10.0.0.1:6443", true},
		{"https://10.0.0.1:8443/", "https://10.0.0.1:8443", true},
		{"http://10.0.0.1:6443", "https://10.0.0.1:6443", true},
		{"[fd00::1]:6443", "https://[fd00::1]:6443", true},
		{"fd00::1", "https://[fd00::1]:6443", true},
		{"", "", false},
		{"https://", "", false},
	}
	for _, tc := range tests {
		got, ok := NormalizeEndpoint(tc.in, 6443)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeEndpoint(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestClusterEndpointSelection(t *testing.T) {
	c := &Cluster{}
	c.Cluster.Hosts = Hosts{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []Role{RoleMaster}},
	}
	if got, ok := c.FirstMasterAPIEndpoint(6443); !ok || got != "https://10.0.0.1:6443" {
		t.Fatalf("FirstMasterAPIEndpoint = (%q, %v)", got, ok)
	}
	c.ControlPlane.Endpoint = "https://api.example.com:6443"
	if got, ok := c.ConfiguredAPIEndpoint(6443); !ok || got != "https://api.example.com:6443" {
		t.Fatalf("ConfiguredAPIEndpoint = (%q, %v)", got, ok)
	}
}

func TestAPIEndpointFallsBackToFirstMaster(t *testing.T) {
	c := &Cluster{}
	c.Cluster.Hosts = Hosts{
		{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
		{Name: "m2", Address: "10.0.0.2", Roles: []Role{RoleMaster}},
	}
	if got, ok := c.APIEndpoint(6443); !ok || got != "https://10.0.0.1:6443" {
		t.Fatalf("APIEndpoint = (%q, %v)", got, ok)
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	if got, ok := c.APIEndpoint(6443); !ok || got != "https://10.0.0.100:6443" {
		t.Fatalf("APIEndpoint = (%q, %v), want external endpoint", got, ok)
	}
}

func TestKubeVIPAddress(t *testing.T) {
	c := &Cluster{}
	c.ControlPlane.KubeVIP = &KubeVIPSpec{Enabled: true}
	if _, ok := c.KubeVIPAddress(); ok {
		t.Fatal("没有 kubeVip.address 时不应返回 kube-vip 地址")
	}
	c.ControlPlane.KubeVIP.Address = "10.0.0.100"
	if got, ok := c.KubeVIPAddress(); !ok || got != "10.0.0.100" {
		t.Fatalf("KubeVIPAddress = (%q, %v)", got, ok)
	}
	c.ControlPlane.KubeVIP.Address = "vip.example.com"
	if _, ok := c.KubeVIPAddress(); ok {
		t.Fatal("DNS 名称不应作为 kube-vip VIP")
	}
	if !c.ControlPlane.KubeVIPEnabled() {
		t.Fatal("kubeVip.enabled=true 时 KubeVIPEnabled 应为 true")
	}
	c.ControlPlane.KubeVIP.Enabled = false
	if c.ControlPlane.KubeVIPEnabled() {
		t.Fatal("kubeVip.enabled=false 时 KubeVIPEnabled 应为 false")
	}
	c.ControlPlane.KubeVIP.Address = "10.0.0.100"
	if _, ok := c.KubeVIPAddress(); ok {
		t.Fatal("未启用 kube-vip 时不应返回 VIP 地址")
	}
	c.ControlPlane.Endpoint = "https://10.0.0.100:6443"
	if got, ok := c.APIEndpoint(6443); !ok || got != "https://10.0.0.100:6443" {
		t.Fatalf("禁用 kube-vip 后 APIEndpoint 仍应使用 endpoint: (%q, %v)", got, ok)
	}
}

// TestEndpointNormalizedForDigests 固定等价写法（尾斜杠/首尾空白）不会造成
// shared/master 配置摘要漂移。
func TestEndpointNormalizedForDigests(t *testing.T) {
	cluster := func(endpoint string) *Cluster {
		c := &Cluster{}
		c.Cluster.Hosts = []Host{
			{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}},
			{Name: "w1", Address: "10.0.0.11", Roles: []Role{RoleWorker}},
		}
		c.ControlPlane.Endpoint = endpoint
		SetDefaults(c)
		return c
	}
	withSlash := cluster("https://api.example.com:6443/")
	withoutSlash := cluster("https://api.example.com:6443")
	if withSlash.ControlPlane.Endpoint != "https://api.example.com:6443" {
		t.Fatalf("SetDefaults 未规范化 endpoint: %q", withSlash.ControlPlane.Endpoint)
	}
	for name, digest := range map[string]func(*Cluster) (string, error){
		"shared": SharedConfigDigest,
		"master": MasterConfigDigest,
	} {
		a, err := digest(withSlash)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		b, err := digest(withoutSlash)
		if err != nil {
			t.Fatalf("%s digest: %v", name, err)
		}
		if a != b {
			t.Fatalf("%s digest differs for equivalent endpoints: %s != %s", name, a, b)
		}
	}
}
