package config

import (
	"fmt"
	"maps"
	"net/netip"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
)

// 默认配置里的占位值。
// init 节点和主机地址无法从代码推导，DefaultCluster 用这两个值生成一份
// 可直接校验的模板；安装前必须按实际环境替换。
const (
	// DefaultInitNode 是第一台 master 的占位名称；默认模板同时给它 worker
	// 角色，让用户直观看到 master/worker 是两个独立角色。
	DefaultInitNode = "master-1"
	// DefaultHostAddress 是第一台 master 的占位地址。
	// 192.0.2.0/24 是 RFC 5737 的文档地址段，不会与真实主机冲突。
	DefaultHostAddress = "192.0.2.1"
)

// DefaultCluster 返回一份填入了全部非追加型内置默认值的集群配置模板。
// cluster.hosts 是占位值（见上面的常量），其余字段都等于 SetDefaults 的结果。
// node.kernelModules / node.sysctls 是追加项，模板中保持为空，默认集合只在
// 生成主机计划时通过 EffectiveKernelModules / EffectiveSysctls 合并。
// 生成的配置可以直接通过 Validate，便于 `kphase config default > cluster.yaml`
// 后按需修改。
func DefaultCluster() *Cluster {
	c := &Cluster{
		Cluster: ClusterSpec{
			Hosts: Hosts{{
				Name:     DefaultInitNode,
				NodeName: NodeNameFromHostname,
				Address:  DefaultHostAddress,
				Roles:    []Role{RoleMaster, RoleWorker},
			}},
		},
	}
	SetDefaults(c)
	return c
}

// SetDefaults 填充集群配置里所有非追加型未设置字段。
// node 主机基线的默认集合由 Effective* 方法在生成计划时合并，不写回配置；
// 这样配置模板和缓存里只保留用户追加/覆盖项，不会把默认项固化成用户配置。
func SetDefaults(c *Cluster) {
	setControlPlaneDefaults(c)
	setNodeDefaults(c)
	setNetworkDefaults(c)
	setAddonsDefaults(c)
}

func setControlPlaneDefaults(c *Cluster) {
	if c.ControlPlane.PKI.KeyAlgorithm == "" {
		c.ControlPlane.PKI.KeyAlgorithm = KeyAlgorithmRSA2048
	}
	if c.ControlPlane.PKI.CAValidity.IsZero() {
		c.ControlPlane.PKI.CAValidity = Duration(constants.DefaultCATTL)
	}
	if c.ControlPlane.PKI.CertValidity.IsZero() {
		c.ControlPlane.PKI.CertValidity = Duration(constants.DefaultCertTTL)
	}
	if c.ControlPlane.Audit.Enabled == nil {
		c.ControlPlane.Audit.Enabled = new(true)
	}
	if c.ControlPlane.Audit.LogMaxAge == nil {
		c.ControlPlane.Audit.LogMaxAge = new(constants.DefaultAuditMaxAge)
	}
	if c.ControlPlane.Audit.LogMaxBackup == nil {
		c.ControlPlane.Audit.LogMaxBackup = new(constants.DefaultAuditMaxBackup)
	}
	if c.ControlPlane.Audit.LogMaxSize == nil {
		c.ControlPlane.Audit.LogMaxSize = new(constants.DefaultAuditMaxSize)
	}
	if c.ControlPlane.APIServer.Port == 0 {
		c.ControlPlane.APIServer.Port = constants.APIServerPort
	}
	if endpoint := strings.TrimSpace(c.ControlPlane.Endpoint); endpoint != "" {
		if normalized, err := ParseAPIEndpoint(endpoint); err == nil {
			c.ControlPlane.Endpoint = normalized
		}
	}
	setVIPDefaults(c)
	if !c.ControlPlane.Etcd.IsExternal() && c.ControlPlane.Etcd.Local.DataDir == "" {
		c.ControlPlane.Etcd.Local.DataDir = constants.EtcdDataDir
	}
}

// setVIPDefaults 只在显式启用 kube-vip 时填充 VIP 默认值。VIP 地址仍由用户
// 通过 kubeVip.address 提供（地址由环境决定，不能有内置默认值）。
func setVIPDefaults(c *Cluster) {
	v := c.ControlPlane.KubeVIP
	if v == nil || !v.Enabled {
		return
	}
	if v.Interface == "" {
		v.Interface = KubeVIPInterfaceAuto
	}
	if v.HealthCheck == nil {
		v.HealthCheck = &KubeVIPHealthCheckSpec{}
	}
	hc := v.HealthCheck
	if hc.Enabled == nil {
		hc.Enabled = new(true)
	}
	if hc.PeriodSeconds == 0 {
		hc.PeriodSeconds = DefaultKubeVIPHealthCheckPeriodSeconds
	}
	if hc.TimeoutSeconds == 0 {
		hc.TimeoutSeconds = DefaultKubeVIPHealthCheckTimeoutSeconds
	}
	if hc.FailureThreshold == 0 {
		hc.FailureThreshold = DefaultKubeVIPHealthCheckFailureThreshold
	}
}

func setNodeDefaults(c *Cluster) {
	if c.Worker.Runtime.Containerd.Root == "" {
		c.Worker.Runtime.Containerd.Root = "/var/lib/containerd"
	}
	if c.Worker.Runtime.Containerd.SystemdCgroup == nil {
		c.Worker.Runtime.Containerd.SystemdCgroup = new(true)
	}
	if c.Worker.Kubelet.RootDir == "" {
		c.Worker.Kubelet.RootDir = constants.KubeletDir
	}
}

func setNetworkDefaults(c *Cluster) {
	n := &c.Cluster.Network
	if n.PodCIDR == "" {
		n.PodCIDR = constants.DefaultPodCIDR
	}
	if n.ServiceCIDR == "" {
		n.ServiceCIDR = constants.DefaultServiceCIDR
	}
	if n.DNSDomain == "" {
		n.DNSDomain = constants.DefaultDNSDomain
	}
	if n.NodeCIDRMaskSize == nil {
		n.NodeCIDRMaskSize = new(constants.DefaultNodeCIDRMaskSize)
	}
	if n.ClusterDNS == "" {
		if dns, err := FirstUsableServiceIP(n.ServiceCIDR, 10); err == nil {
			n.ClusterDNS = dns
		} else {
			n.ClusterDNS = constants.DefaultClusterDNS
		}
	}
	if n.KubeRouter.Enabled == nil {
		n.KubeRouter.Enabled = new(true)
	}
	if n.KubeRouter.RunRouter == nil {
		n.KubeRouter.RunRouter = new(true)
	}
	if n.KubeRouter.RunFirewall == nil {
		n.KubeRouter.RunFirewall = new(true)
	}
	if n.KubeRouter.EnableOverlay == nil {
		n.KubeRouter.EnableOverlay = new(true)
	}
	if n.KubeRouter.OverlayType == "" {
		n.KubeRouter.OverlayType = "subnet"
	}
	if n.KubeRouter.ClusterASN == nil {
		n.KubeRouter.ClusterASN = new(int64(64512))
	}
	if n.KubeProxy.Enabled == nil {
		n.KubeProxy.Enabled = new(true)
	}
	if n.KubeProxy.Mode == "" {
		n.KubeProxy.Mode = KubeProxyModeIPVS
	}
	// scheduler 只对 ipvs 有意义：默认配置里的 rr 在改成 iptables/nftables 后
	// 自动清掉，避免用户只改 mode 就被校验拒绝。
	if n.KubeProxy.Mode != KubeProxyModeIPVS && n.KubeProxy.Scheduler == KubeProxyDefaultScheduler {
		n.KubeProxy.Scheduler = ""
	}
	if n.KubeProxy.Scheduler == "" && n.KubeProxy.Mode == KubeProxyModeIPVS {
		n.KubeProxy.Scheduler = KubeProxyDefaultScheduler
	}
}

// DefaultKernelModules 返回当前网络配置对应的默认内核模块清单。
// 返回的是新切片，调用方可以安全修改。
func DefaultKernelModules(c *Cluster) []string {
	out := []string{"overlay", "br_netfilter", "nf_conntrack"}
	if c.KubeProxyEnabled() {
		if c.Cluster.Network.KubeProxy.Mode == KubeProxyModeNFTables {
			out = append(out, "nf_tables")
		} else {
			out = append(out, "ip_vs", "ip_vs_rr", "ip_vs_wrr", "ip_vs_sh")
		}
	}
	if c.KubeRouterEnabled() &&
		(c.Cluster.Network.KubeRouter.EnableOverlay == nil || *c.Cluster.Network.KubeRouter.EnableOverlay) {
		out = append(out, "ipip")
	}
	return out
}

// DefaultSysctls 返回默认 sysctl 集合。每次调用都返回新 map。
func DefaultSysctls() map[string]string {
	return map[string]string{
		"net.ipv4.ip_forward":                "1",
		"net.bridge.bridge-nf-call-iptables": "1",
		"fs.inotify.max_user_instances":      "8192",
		"fs.inotify.max_user_watches":        "524288",
	}
}

// EffectiveKernelModules 返回默认清单与用户追加项合并、去重后的生效清单。
// 默认项按固定的网络推导顺序在前，用户项按声明顺序追加；同名模块只保留
// 第一次出现的位置（即默认项优先）。
func (c *Cluster) EffectiveKernelModules() []string {
	return mergeKernelModules(DefaultKernelModules(c), c.Node.KernelModules)
}

// EffectiveSysctls 返回默认集合与用户配置合并后的生效 map。
// 同名键以 cfg.Node.Sysctls 中的值为准，其他用户键追加。
func (c *Cluster) EffectiveSysctls() map[string]string {
	return mergeSysctls(DefaultSysctls(), c.Node.Sysctls)
}

// mergeKernelModules 按 defaults、configured 的顺序合并并去重。
func mergeKernelModules(defaults, configured []string) []string {
	out := make([]string, 0, len(defaults)+len(configured))
	seen := make(map[string]struct{}, len(defaults)+len(configured))
	for _, list := range [][]string{defaults, configured} {
		for _, name := range list {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

// mergeSysctls 复制 defaults 后让 configured 覆盖同名键。
func mergeSysctls(defaults, configured map[string]string) map[string]string {
	out := make(map[string]string, len(defaults)+len(configured))
	maps.Copy(out, defaults)
	maps.Copy(out, configured)
	return out
}

func setAddonsDefaults(c *Cluster) {
	if c.Addons.CoreDNS.Enabled == nil {
		c.Addons.CoreDNS.Enabled = new(true)
	}
	if c.Addons.CoreDNS.Replicas == nil {
		c.Addons.CoreDNS.Replicas = new(int32(2))
	}
	if *c.Addons.CoreDNS.Enabled && len(c.Addons.CoreDNS.Upstream) == 0 {
		c.Addons.CoreDNS.Upstream = []string{"/etc/resolv.conf"}
	}
}

// FirstUsableServiceIP 返回 CIDR 中第 n 个可用地址
// （n=1 是网络地址之后的第一个地址）。
// 默认 clusterDNS 是 Service 网段第 10 个地址：10.96.0.0/12 → 10.96.0.10。
// 网络地址本身不用，所以从 network+1 开始数。
func FirstUsableServiceIP(cidr string, n int) (string, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return "", err
	}
	if n < 1 {
		n = 1
	}
	addr := prefix.Masked().Addr()
	for i := 0; i < n; i++ {
		addr = addr.Next()
		if !prefix.Contains(addr) {
			return "", fmt.Errorf("service CIDR %s is too small for the default cluster DNS address", cidr)
		}
	}
	return addr.String(), nil
}

// CertValidity 返回叶子证书的有效期。
func (c *Cluster) CertValidity() time.Duration { return c.ControlPlane.PKI.CertValidity.D() }

// CAValidity 返回 CA 的有效期。
func (c *Cluster) CAValidity() time.Duration { return c.ControlPlane.PKI.CAValidity.D() }
