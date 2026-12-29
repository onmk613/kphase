package config

// NetworkSpec 配置 Pod 与 Service 网络。
type NetworkSpec struct {
	PodCIDR          string         `json:"podCIDR,omitempty" yaml:"podCIDR,omitempty"`
	ServiceCIDR      string         `json:"serviceCIDR,omitempty" yaml:"serviceCIDR,omitempty"`
	ClusterDNS       string         `json:"clusterDNS,omitempty" yaml:"clusterDNS,omitempty"`
	DNSDomain        string         `json:"dnsDomain,omitempty" yaml:"dnsDomain,omitempty"`
	NodeCIDRMaskSize *int32         `json:"nodeCIDRMaskSize,omitzero" yaml:"nodeCIDRMaskSize,omitempty"`
	KubeRouter       KubeRouterSpec `json:"kubeRouter,omitempty" yaml:"kubeRouter,omitempty"`
	KubeProxy        KubeProxySpec  `json:"kubeProxy,omitempty" yaml:"kubeProxy,omitempty"`
}

// KubeRouterSpec 配置 kube-router。
type KubeRouterSpec struct {
	// Enabled 控制是否部署 kphase 托管的 kube-router，默认 true。
	// 关闭后由用户自行部署第三方 CNI；kphase 不创建 kube-router 集群对象。
	Enabled *bool `json:"enabled,omitzero" yaml:"enabled,omitempty"`
	// Version 是 kube-router 的版本覆盖；Image 是完整的镜像引用覆盖。
	// 为空时使用 BOM 默认值。
	Version       string            `json:"version,omitempty" yaml:"version,omitempty"`
	Image         string            `json:"image,omitempty" yaml:"image,omitempty"`
	RunRouter     *bool             `json:"runRouter,omitzero" yaml:"runRouter,omitempty"`
	RunFirewall   *bool             `json:"runFirewall,omitzero" yaml:"runFirewall,omitempty"`
	EnableOverlay *bool             `json:"enableOverlay,omitzero" yaml:"enableOverlay,omitempty"`
	OverlayType   string            `json:"overlayType,omitempty" yaml:"overlayType,omitempty"`
	ClusterASN    *int64            `json:"clusterAsn,omitzero" yaml:"clusterAsn,omitempty"`
	MTU           int               `json:"mtu,omitzero" yaml:"mtu,omitempty"`
	ExtraArgs     map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}

// KubeRouterEnabled 报告是否部署 kphase 管理的 kube-router。
// 未显式配置时默认为 true；关闭后由用户自行提供 CNI。
func (c *Cluster) KubeRouterEnabled() bool {
	if c == nil {
		return false
	}
	if c.Cluster.Network.KubeRouter.Enabled == nil {
		return true
	}
	return *c.Cluster.Network.KubeRouter.Enabled
}

// KubeProxySpec 配置 kube-proxy。
// kube-proxy 以 hostNetwork DaemonSet 运行，使用自己的 ServiceAccount token
// 访问 apiserver；kube-router 只负责 CNI，不承担 Service 代理。
type KubeProxySpec struct {
	// Enabled 控制是否部署 kube-proxy；默认 true。
	// 使用 Cilium/Calico 等自带 kube-proxy replacement 的 CNI 时置为 false。
	Enabled *bool `json:"enabled,omitzero" yaml:"enabled,omitempty"`
	// Image 是 kube-proxy 的完整镜像引用覆盖；为空时使用 BOM 默认值。
	// kube-proxy 的版本跟随顶层 kubernetesVersion，不能单独覆盖。
	Image string `json:"image,omitempty" yaml:"image,omitempty"`
	// Mode 是代理模式：ipvs（默认）、iptables、nftables。
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty"`
	// Scheduler 是 IPVS 调度器，默认 rr；仅 mode=ipvs 时有效。
	Scheduler string `json:"scheduler,omitempty" yaml:"scheduler,omitempty"`
}

// KubeProxyEnabled 报告是否部署 kphase 管理的 kube-proxy。
// 未显式配置时默认为 true；kube-router 只负责 CNI，不接管 Service 代理。
func (c *Cluster) KubeProxyEnabled() bool {
	if c == nil {
		return false
	}
	if c.Cluster.Network.KubeProxy.Enabled == nil {
		return true
	}
	return *c.Cluster.Network.KubeProxy.Enabled
}

// ServiceProxyMode 返回实际生效的 Service 代理实现。
func ServiceProxyMode(c *Cluster) string {
	if c.KubeProxyEnabled() {
		return "kube-proxy"
	}
	return "external"
}
