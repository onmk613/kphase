package network

import (
	"net"
	"net/url"
	"strconv"

	corev1 "k8s.io/api/core/v1"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// daemonSetAPIServer 返回 hostNetwork DaemonSet kubeconfig 使用的 apiserver 地址：
// controlPlane.endpoint（kube-vip VIP 或外部 LB/DNS），缺失时回退到第一台 master。
// DaemonSet 的 Pod 运行在 worker/mixed 节点上，不能假设 127.0.0.1 是 apiserver
// （纯 master 不运行这些 Pod）。
func daemonSetAPIServer(c *render.Context) string {
	if c == nil || c.Cluster == nil {
		return endpointURL("127.0.0.1", constants.APIServerPort)
	}
	port := c.Cluster.APIServerPort()
	if ep, ok := c.Cluster.APIEndpoint(port); ok {
		return ep
	}
	return endpointURL("127.0.0.1", port)
}

func endpointURL(host string, port int) string {
	return "https://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// daemonSetDNSPolicy 给 hostNetwork 的 kube-proxy/kube-router 选择 DNS 策略。
// 使用 IP endpoint 时不需要域名解析，保留
// ClusterFirstWithHostNet；controlPlane.endpoint 是主机名时绝不能走集群 DNS：
// CoreDNS 尚未部署、ClusterIP 又依赖 kube-proxy，会形成首装死锁。此时用宿主
// 的 DNS（Default），让外部 VIP 域名在 CNI 尚未就绪时也可解析。
func daemonSetDNSPolicy(c *render.Context) corev1.DNSPolicy {
	u, err := url.Parse(daemonSetAPIServer(c))
	if err != nil {
		return corev1.DNSClusterFirstWithHostNet
	}
	if net.ParseIP(u.Hostname()) != nil {
		return corev1.DNSClusterFirstWithHostNet
	}
	return corev1.DNSDefault
}
