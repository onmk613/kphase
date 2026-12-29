package config

import (
	"fmt"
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

// DefaultCluster 返回一份填入了全部内置默认值的完整集群配置。
// cluster.hosts 是占位值（见上面的常量），其余字段都等于 SetDefaults 的结果。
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

// SetDefaults 填充集群配置里所有未设置的字段。
// 默认值只在这里定义一次；渲染、校验、diff 都以 SetDefaults 之后的对象为准。
func SetDefaults(c *Cluster) {
	setControlPlaneDefaults(c)
	setNodeDefaults(c)
	setNetworkDefaults(c)
	setHostDefaults(c)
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

// setHostDefaults 把 K8s 必需的内核模块与 sysctl 写成显式配置值。
// 用户可以在 cluster.yaml 里直接看到并调整整份清单；没有隐藏的默认值 +
// extra 追加模式。显式写空列表/空 map 表示一项都不做。
func setHostDefaults(c *Cluster) {
	if c.Node.KernelModules == nil {
		c.Node.KernelModules = defaultKernelModules(c)
	}
	if c.Node.Sysctls == nil {
		c.Node.Sysctls = defaultSysctls()
	}
}

func defaultKernelModules(c *Cluster) []string {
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

func defaultSysctls() map[string]string {
	return map[string]string{
		"net.ipv4.ip_forward":                "1",
		"net.bridge.bridge-nf-call-iptables": "1",
		"fs.inotify.max_user_instances":      "8192",
		"fs.inotify.max_user_watches":        "524288",
	}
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
