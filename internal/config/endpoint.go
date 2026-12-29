package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// EndpointHost 从 host[:port] 或 URL 中提取主机名；解析失败时返回空串。
func EndpointHost(endpoint string) string {
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// NormalizeEndpoint 把 apiserver 地址规范成 https://host:port 形式。
// 缺少端口时补 defaultPort；空串或无法解析时返回 ok=false。
// 这是 endpoint 渲染的唯一实现：kubeconfig、network 与 cluster-info
// 都必须落成同一种 URL 形式。
func NormalizeEndpoint(endpoint string, defaultPort int) (string, bool) {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		return "", false
	}
	ep = strings.TrimPrefix(ep, "https://")
	ep = strings.TrimPrefix(ep, "http://")
	if ep == "" || strings.HasSuffix(ep, ":") {
		return "", false
	}
	host, port, err := net.SplitHostPort(ep)
	if err != nil {
		host = strings.Trim(ep, "[]")
		port = strconv.Itoa(defaultPort)
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 {
		port = strconv.Itoa(defaultPort)
	}
	if host == "" {
		return "", false
	}
	return "https://" + net.JoinHostPort(host, port), true
}

// ConfiguredAPIEndpoint 返回配置的集群稳定 API 入口（controlPlane.endpoint）。
// 没有显式入口时返回 ok=false，由调用方决定是否回退到第一台 master。
func (c *Cluster) ConfiguredAPIEndpoint(defaultPort int) (string, bool) {
	if c == nil {
		return "", false
	}
	endpoint := strings.TrimSpace(c.ControlPlane.Endpoint)
	if endpoint == "" {
		return "", false
	}
	return NormalizeEndpoint(endpoint, defaultPort)
}

// APIEndpoint 返回集群 API 入口：优先 controlPlane.endpoint，否则回退到
// 第一台 master 的地址。worker 的 kubelet / DaemonSet kubeconfig
// 使用这个入口；master 本机组件仍直连 127.0.0.1。
func (c *Cluster) APIEndpoint(defaultPort int) (string, bool) {
	if c == nil {
		return "", false
	}
	if ep, ok := c.ConfiguredAPIEndpoint(defaultPort); ok {
		return ep, true
	}
	return c.FirstMasterAPIEndpoint(defaultPort)
}

// KubeVIPAddress 返回 kube-vip 应绑定的 IPv4 VIP（kubeVip.address）。只在启用
// kube-vip 且配置通过校验后用于渲染；调用方不要依赖它做输入校验。
func (c *Cluster) KubeVIPAddress() (string, bool) {
	if c == nil || !c.ControlPlane.KubeVIPEnabled() {
		return "", false
	}
	ip := net.ParseIP(strings.TrimSpace(c.ControlPlane.KubeVIP.Address))
	if ip == nil || ip.To4() == nil {
		return "", false
	}
	return ip.To4().String(), true
}

// HasPureWorkers 报告是否存在只承担 worker 角色的节点。只有这类节点需要通过
// 集群 API 入口（kube-vip VIP 或外部 LB）访问 apiserver；带 master 角色的
// 节点本机组件直连 127.0.0.1。
func (c *Cluster) HasPureWorkers() bool {
	if c == nil {
		return false
	}
	for _, h := range c.Cluster.Hosts {
		if h.IsWorker() && !h.IsMaster() {
			return true
		}
	}
	return false
}

// FirstMasterAPIEndpoint 返回 cluster.hosts 中第一个有地址的 master。
func (c *Cluster) FirstMasterAPIEndpoint(defaultPort int) (string, bool) {
	if c == nil {
		return "", false
	}
	for _, m := range c.Cluster.Hosts.Masters() {
		if m.Address == "" {
			continue
		}
		return NormalizeEndpoint(net.JoinHostPort(m.Address, strconv.Itoa(defaultPort)), defaultPort)
	}
	return "", false
}

// ParseAPIEndpoint 严格解析一个 apiserver 入口：必须是带显式端口的 https URL，
// 例如 https://10.0.0.100:6443。
// 与 NormalizeEndpoint 的区别：后者为渲染路径做“尽量能解析”的兜底，
// 这里用于配置校验，必须拒绝路径、查询串、非法端口和 IPv6。
func ParseAPIEndpoint(endpoint string) (string, error) {
	if endpoint == "" {
		return "", fmt.Errorf("endpoint must not be empty")
	}
	if strings.TrimSpace(endpoint) != endpoint {
		return "", fmt.Errorf("endpoint must not contain surrounding whitespace")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid endpoint: %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("endpoint scheme must be https, got %q", u.Scheme)
	}
	if err := rejectURLExtras(u); err != nil {
		return "", err
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("endpoint must not contain a path")
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("endpoint has no host")
	}
	if strings.Contains(host, ":") {
		return "", fmt.Errorf("IPv6 endpoints are not supported yet")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !ip.IsGlobalUnicast() {
			return "", fmt.Errorf("endpoint host %q must be a routable unicast IPv4 address or a DNS name", host)
		}
	} else {
		name := strings.ToLower(strings.TrimSuffix(host, "."))
		if name == "localhost" || strings.HasSuffix(name, ".localhost") {
			return "", fmt.Errorf("endpoint host %q must not be localhost or a loopback name", host)
		}
		if strings.Trim(name, "0123456789.") == "" {
			return "", fmt.Errorf("invalid endpoint host %q", host)
		}
		if err := validateCertSAN(host); err != nil {
			return "", fmt.Errorf("invalid endpoint host %q: %w", host, err)
		}
	}
	port := u.Port()
	if port == "" {
		return "", fmt.Errorf("endpoint must include an explicit port, for example https://10.0.0.100:6443")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 || n > 65535 {
		return "", fmt.Errorf("invalid port %q", port)
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// rejectURLExtras 拒绝 userinfo、查询串与 fragment。ParseAPIEndpoint（apiserver
// 入口）与 validateEtcdEndpoint（external etcd endpoints）共用，两类 endpoint
// 都是"原样进入组件 flag"的 URL，带 userinfo/query/fragment 的值要么被组件忽略、
// 要么把凭据写进 unit 文件。
func rejectURLExtras(u *url.URL) error {
	if u.User != nil {
		return fmt.Errorf("endpoint must not contain userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("endpoint must not contain query or fragment")
	}
	return nil
}
