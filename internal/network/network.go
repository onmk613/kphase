package network

import (
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/render"
)

// networkSpec 返回网络配置（network 段），上下文不完整时返回零值：
// 纯计算函数不必因为缺少上下文而报错，真正的校验在渲染入口。
func networkSpec(c *render.Context) clusterconfig.NetworkSpec {
	if c == nil || c.Cluster == nil {
		return clusterconfig.NetworkSpec{}
	}
	return c.Cluster.Cluster.Network
}

// boolValue 解引用可选 bool 并给出默认值。
func boolValue(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

// kubeRouterDeployed 报告是否必须存在 kube-router DaemonSet。
func kubeRouterDeployed(c *render.Context) bool {
	return c != nil && c.Cluster != nil && c.Cluster.KubeRouterEnabled()
}
