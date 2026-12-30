package config

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
)

func TestFirstUsableServiceIP(t *testing.T) {
	cases := []struct {
		cidr string
		n    int
		want string
	}{
		{"10.96.0.0/12", 10, "10.96.0.10"},
		{"10.96.0.0/16", 1, "10.96.0.1"},
		{"10.96.0.0/16", 2, "10.96.0.2"},
		{"172.20.0.0/16", 10, "172.20.0.10"},
	}
	for _, tc := range cases {
		got, err := FirstUsableServiceIP(tc.cidr, tc.n)
		if err != nil {
			t.Fatalf("FirstUsableServiceIP(%q,%d): %v", tc.cidr, tc.n, err)
		}
		if got != tc.want {
			t.Errorf("FirstUsableServiceIP(%q,%d) = %s, want %s", tc.cidr, tc.n, got, tc.want)
		}
	}
	if _, err := FirstUsableServiceIP("not-a-cidr", 1); err == nil {
		t.Error("invalid CIDR must fail")
	}
}

// TestDefaultClusterIsValid 校验生成的默认配置足够完整，
// 无需手工修改即可通过校验。
func TestDefaultClusterIsValid(t *testing.T) {
	c := DefaultCluster()
	if res := Validate(c); !res.OK() {
		t.Fatalf("DefaultCluster does not validate: %v", res.Err())
	}
	host, ok := c.Cluster.Hosts.FindHost(DefaultInitNode)
	if !ok || !host.IsMaster() || !host.IsWorker() {
		t.Fatalf("init host %q 应为 master+worker 混合角色: %+v", DefaultInitNode, host)
	}
	if host.Address != DefaultHostAddress {
		t.Fatalf("init host address = %q, want %q", host.Address, DefaultHostAddress)
	}
	if c.Cluster.Network.ClusterDNS != constants.DefaultClusterDNS {
		t.Fatalf("clusterDNS = %q, want %q", c.Cluster.Network.ClusterDNS, constants.DefaultClusterDNS)
	}
}

func TestValidateComponentVersions(t *testing.T) {
	c := DefaultCluster()
	c.Addons.CoreDNS.Version = "v1.14.7"
	c.Worker.Runtime.Containerd.Version = "v2.4.3"
	c.Worker.Runtime.Runc.Version = "v1.5.3"
	c.Worker.Runtime.CNIPlugins.Version = "v1.9.2"
	c.Worker.Runtime.Pause.Version = "3.10.3"
	c.ControlPlane.Etcd.Local.Version = "v3.7.5"
	c.Cluster.Network.KubeRouter.Version = "v2.12.1"
	c.ControlPlane.KubeVIP = &KubeVIPSpec{Version: "v1.3.4"}
	if res := Validate(c); !res.OK() {
		t.Fatalf("各组件下的版本覆盖应通过: %v", res.Err())
	}

	// kubernetesVersion 是 k8s 组件的唯一入口，结构校验只看格式。
	for _, version := range []string{"v1.37.4", "1.37.4"} {
		c = DefaultCluster()
		c.KubernetesVersion = version
		if res := Validate(c); !res.OK() {
			t.Fatalf("合法 kubernetesVersion %q 应通过: %v", version, res.Err())
		}
	}
	for _, bad := range []string{"v1.37", "v1.37.4-rc.1", "latest", "v1.37.x", "vv1.37.4"} {
		c := DefaultCluster()
		c.KubernetesVersion = bad
		if res := Validate(c); res.OK() {
			t.Errorf("kubernetesVersion %q 应被拒绝", bad)
		}
	}

	// 只写了空白不是"没有覆盖"，必须报错而不是悄悄回退到 BOM 默认版本。
	for _, mutate := range []func(*Cluster){
		func(c *Cluster) { c.Addons.CoreDNS.Version = " " },
		func(c *Cluster) { c.Worker.Runtime.Containerd.Version = "\t" },
		func(c *Cluster) { c.Worker.Runtime.Runc.Version = " " },
		func(c *Cluster) { c.Worker.Runtime.CNIPlugins.Version = " " },
		func(c *Cluster) { c.Worker.Runtime.Pause.Version = " " },
		func(c *Cluster) { c.ControlPlane.Etcd.Local.Version = " " },
		func(c *Cluster) { c.Cluster.Network.KubeRouter.Version = " " },
		func(c *Cluster) { c.ControlPlane.KubeVIP = &KubeVIPSpec{Version: " "} },
	} {
		c := DefaultCluster()
		mutate(c)
		if res := Validate(c); res.OK() {
			t.Errorf("空白组件版本应被拒绝: %+v", c)
		}
	}
}

func TestVersionOverridesCollectsComponentVersions(t *testing.T) {
	c := DefaultCluster()
	c.KubernetesVersion = " v1.37.4 "
	c.Addons.CoreDNS.Version = "v1.14.7"
	c.Worker.Runtime.Containerd.Version = "v2.4.3"
	c.Worker.Runtime.Runc.Version = "v1.5.3"
	c.Worker.Runtime.CNIPlugins.Version = "v1.9.2"
	c.Worker.Runtime.Pause.Version = "3.10.3"
	c.ControlPlane.Etcd.Local.Version = "v3.7.5"
	c.Cluster.Network.KubeRouter.Version = "v2.12.1"
	c.ControlPlane.KubeVIP = &KubeVIPSpec{Version: "v1.3.4"}

	pins := c.VersionOverrides()
	for name, want := range map[string]string{
		"coredns": "v1.14.7", "containerd": "v2.4.3", "runc": "v1.5.3",
		"cni-plugins": "v1.9.2", "pause": "3.10.3", "etcd": "v3.7.5",
		"kube-router": "v2.12.1", "kube-vip": "v1.3.4",
	} {
		if pins[name] != want {
			t.Errorf("%s = %q, want %q", name, pins[name], want)
		}
	}
	for _, name := range constants.KubernetesComponentNames() {
		if pins[name] != "v1.37.4" {
			t.Errorf("%s = %q, want v1.37.4", name, pins[name])
		}
	}
	if len(pins) != len(constants.KubernetesComponentNames())+8 {
		t.Fatalf("覆盖数量 = %d: %v", len(pins), pins)
	}

	// 空值不产生任何 k8s 覆盖。
	empty := DefaultCluster()
	if got := empty.VersionOverrides(); got != nil {
		t.Fatalf("空配置应返回 nil: %v", got)
	}
	var nilCluster *Cluster
	if got := nilCluster.VersionOverrides(); got != nil {
		t.Fatalf("nil cluster 应返回 nil: %v", got)
	}
}

// TestKubeProxyDefaults 锁定 Service 代理默认由 kube-proxy（IPVS）承担。
func TestKubeProxyDefaults(t *testing.T) {
	c := DefaultCluster()
	if !c.KubeProxyEnabled() {
		t.Fatal("kube-proxy 默认应启用")
	}
	if c.Cluster.Network.KubeProxy.Mode != KubeProxyModeIPVS {
		t.Fatalf("kubeProxy.mode = %q，期望 %q", c.Cluster.Network.KubeProxy.Mode, KubeProxyModeIPVS)
	}
	if c.Cluster.Network.KubeProxy.Scheduler != KubeProxyDefaultScheduler {
		t.Fatalf("kubeProxy.scheduler = %q，期望 %q", c.Cluster.Network.KubeProxy.Scheduler, KubeProxyDefaultScheduler)
	}
	if got := ServiceProxyMode(c); got != "kube-proxy" {
		t.Fatalf("ServiceProxyMode = %q", got)
	}
	c.Cluster.Network.KubeProxy.Enabled = new(false)
	if got := ServiceProxyMode(c); got != "external" {
		t.Fatalf("关闭 kube-proxy 后 ServiceProxyMode = %q", got)
	}
}

// TestKubeRouterDefaults 锁定 kube-router 默认启用，并验证关闭后不再默认加载
// overlay 所需的 ipip 模块。
func TestKubeRouterDefaults(t *testing.T) {
	c := DefaultCluster()
	if !c.KubeRouterEnabled() {
		t.Fatal("kube-router 默认应启用")
	}
	if c.Cluster.Network.KubeRouter.Enabled == nil || !*c.Cluster.Network.KubeRouter.Enabled {
		t.Fatalf("kubeRouter.enabled 默认值未写回配置: %+v", c.Cluster.Network.KubeRouter)
	}
	c.Cluster.Network.KubeRouter.Enabled = new(false)
	if c.KubeRouterEnabled() {
		t.Fatal("kubeRouter.enabled=false 时 KubeRouterEnabled 应为 false")
	}
	for _, module := range DefaultKernelModules(c) {
		if module == "ipip" {
			t.Fatal("关闭 kube-router 后不应默认加载 ipip overlay 模块")
		}
	}
}

// TestValidateKubeProxy 覆盖 mode/scheduler 与受管 extraArgs 的校验。
func TestValidateRegistryCredentials(t *testing.T) {
	cases := []struct {
		name string
		auth RegistryAuthSpec
		ok   bool
	}{
		{"both", RegistryAuthSpec{Username: "u", Password: "p"}, true},
		{"neither", RegistryAuthSpec{CAFile: "/usr/local/kphase/ca.crt"}, true},
		{"username only", RegistryAuthSpec{Username: "u"}, false},
		{"password only", RegistryAuthSpec{Password: "p"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultCluster()
			c.Worker.Runtime.Containerd.Registries.Configs = map[string]RegistryAuthSpec{"reg.internal:5000": tc.auth}
			if got := Validate(c).OK(); got != tc.ok {
				t.Fatalf("Validate OK = %v，期望 %v：%v", got, tc.ok, Validate(c).Err())
			}
		})
	}
}

func TestValidateHostTaints(t *testing.T) {
	cases := []struct {
		name   string
		taints []string
		ok     bool
	}{
		{"empty", nil, true},
		{"no effect, defaults to NoSchedule", []string{"dedicated=infra"}, true},
		{"explicit NoSchedule", []string{"dedicated=infra:NoSchedule"}, true},
		{"PreferNoSchedule", []string{"dedicated=infra:PreferNoSchedule"}, true},
		{"NoExecute", []string{"dedicated=infra:NoExecute"}, true},
		{"bad effect", []string{"dedicated=infra:Bad"}, false},
		{"empty key", []string{"=infra:NoSchedule"}, false},
		{"empty item", []string{""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultCluster()
			c.Cluster.Hosts[0].Taints = tc.taints
			if got := Validate(c).OK(); got != tc.ok {
				t.Fatalf("Validate OK = %v，期望 %v：%v", got, tc.ok, Validate(c).Err())
			}
		})
	}
}

func TestValidateKubeProxy(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Cluster)
		ok     bool
	}{
		{"ipvs default", func(*Cluster) {}, true},
		{"iptables", func(c *Cluster) { c.Cluster.Network.KubeProxy.Mode = KubeProxyModeIPTables; SetDefaults(c) }, true},
		{"nftables", func(c *Cluster) { c.Cluster.Network.KubeProxy.Mode = KubeProxyModeNFTables; SetDefaults(c) }, true},
		{"bad mode", func(c *Cluster) { c.Cluster.Network.KubeProxy.Mode = "userspace" }, false},
		{"scheduler on iptables", func(c *Cluster) {
			c.Cluster.Network.KubeProxy.Mode = KubeProxyModeIPTables
			c.Cluster.Network.KubeProxy.Scheduler = "rr"
		}, false},
		{"kube-router service proxy", func(c *Cluster) {
			c.Cluster.Network.KubeRouter.ExtraArgs = map[string]string{"run-service-proxy": "true"}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultCluster()
			tc.mutate(c)
			if got := Validate(c).OK(); got != tc.ok {
				t.Fatalf("Validate OK = %v，期望 %v：%v", got, tc.ok, Validate(c).Err())
			}
		})
	}
}

// TestSetDefaultsDerivesClusterDNS 校验文档中描述的默认值推导。
func TestSetDefaultsDerivesClusterDNS(t *testing.T) {
	c := &Cluster{}
	c.Cluster.Hosts = []Host{{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}}}
	c.Cluster.Network.ServiceCIDR = "172.20.0.0/16"
	SetDefaults(c)
	if c.Cluster.Network.ClusterDNS != "172.20.0.10" {
		t.Fatalf("clusterDNS = %s, want 172.20.0.10", c.Cluster.Network.ClusterDNS)
	}
	// 显式给出的 clusterDNS 不能被默认值覆盖。
	c2 := &Cluster{}
	c2.Cluster.Hosts = []Host{{Name: "m1", Address: "10.0.0.1", Roles: []Role{RoleMaster}}}
	c2.Cluster.Network.ClusterDNS = "10.96.0.99"
	SetDefaults(c2)
	if c2.Cluster.Network.ClusterDNS != "10.96.0.99" {
		t.Fatalf("explicit clusterDNS was overwritten: %s", c2.Cluster.Network.ClusterDNS)
	}
}

func TestHostBaselineMergesDefaultsAndConfiguredValues(t *testing.T) {
	c := DefaultCluster()
	wantModules := []string{"overlay", "br_netfilter", "nf_conntrack", "ip_vs", "ip_vs_rr", "ip_vs_wrr", "ip_vs_sh", "ipip"}
	if len(c.Node.KernelModules) != 0 || len(c.Node.Sysctls) != 0 {
		t.Fatalf("默认模板不应展开追加型主机基线: %v / %v", c.Node.KernelModules, c.Node.Sysctls)
	}
	wantSysctls := map[string]string{
		"net.ipv4.ip_forward":                "1",
		"net.bridge.bridge-nf-call-iptables": "1",
		"fs.inotify.max_user_instances":      "8192",
		"fs.inotify.max_user_watches":        "524288",
	}
	if !slices.Equal(c.EffectiveKernelModules(), wantModules) {
		t.Fatalf("默认生效 kernelModules = %v, want %v", c.EffectiveKernelModules(), wantModules)
	}
	if !maps.Equal(c.EffectiveSysctls(), wantSysctls) {
		t.Fatalf("默认生效 sysctls = %v, want %v", c.EffectiveSysctls(), wantSysctls)
	}
	raw, err := MarshalCluster(c)
	if err != nil {
		t.Fatalf("MarshalCluster: %v", err)
	}
	if strings.Contains(string(raw), "kernelModules") || strings.Contains(string(raw), "sysctls") {
		t.Fatalf("config default 模板不应输出默认主机基线: %s", raw)
	}

	nft := &Cluster{}
	nft.Cluster.Network.KubeProxy.Mode = KubeProxyModeNFTables
	SetDefaults(nft)
	wantNFT := []string{"overlay", "br_netfilter", "nf_conntrack", "nf_tables", "ipip"}
	if len(nft.Node.KernelModules) != 0 {
		t.Fatalf("SetDefaults 不应把默认模块写回用户配置: %v", nft.Node.KernelModules)
	}
	if !slices.Equal(nft.EffectiveKernelModules(), wantNFT) {
		t.Fatalf("nftables 默认模块 = %v, want %v", nft.EffectiveKernelModules(), wantNFT)
	}

	custom := &Cluster{}
	configuredModules := []string{"zfs", "overlay", "zfs", "br_netfilter"}
	custom.Node.KernelModules = configuredModules
	custom.Node.Sysctls = map[string]string{
		"net.ipv4.ip_forward": "0",
		"vm.max_map_count":    "262144",
	}
	SetDefaults(custom)
	if !slices.Equal(custom.Node.KernelModules, configuredModules) {
		t.Fatalf("SetDefaults 不应改写用户追加项: %v", custom.Node.KernelModules)
	}
	wantCustomModules := append(append([]string{}, wantModules...), "zfs")
	if !slices.Equal(custom.EffectiveKernelModules(), wantCustomModules) {
		t.Fatalf("追加内核模块 = %v, want %v", custom.EffectiveKernelModules(), wantCustomModules)
	}
	if got := custom.EffectiveSysctls()["net.ipv4.ip_forward"]; got != "0" {
		t.Fatalf("用户 sysctl 应覆盖默认值，实际 %q", got)
	}
	if got := custom.EffectiveSysctls()["vm.max_map_count"]; got != "262144" {
		t.Fatalf("额外 sysctl 未追加，实际 %q", got)
	}
	for key, want := range map[string]string{
		"net.bridge.bridge-nf-call-iptables": "1",
		"fs.inotify.max_user_instances":      "8192",
		"fs.inotify.max_user_watches":        "524288",
	} {
		if got := custom.EffectiveSysctls()[key]; got != want {
			t.Fatalf("默认 sysctl %s = %q, want %q", key, got, want)
		}
	}

	empty := &Cluster{}
	empty.Node.KernelModules = []string{}
	empty.Node.Sysctls = map[string]string{}
	SetDefaults(empty)
	if !slices.Equal(empty.EffectiveKernelModules(), wantModules) {
		t.Fatalf("显式空模块列表仍应使用默认集合: %v", empty.EffectiveKernelModules())
	}
	if !maps.Equal(empty.EffectiveSysctls(), wantSysctls) {
		t.Fatalf("显式空 sysctls 仍应使用默认集合: %v", empty.EffectiveSysctls())
	}
}
