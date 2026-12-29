package config

import "strings"

// ImageOverrides 把分散在各组件下的镜像引用收集成“组件名 -> 完整镜像引用”，
// 供 BOM 应用与打包使用。没有覆盖时返回 nil。
func (c *Cluster) ImageOverrides() map[string]string {
	if c == nil {
		return nil
	}
	out := map[string]string{}
	add := func(name, raw string) {
		if image := strings.TrimSpace(raw); image != "" {
			out[name] = image
		}
	}
	add("pause", c.Worker.Runtime.Pause.Image)
	add("kube-proxy", c.Cluster.Network.KubeProxy.Image)
	add("kube-router", c.Cluster.Network.KubeRouter.Image)
	add("coredns", c.Addons.CoreDNS.Image)
	if len(out) == 0 {
		return nil
	}
	return out
}
