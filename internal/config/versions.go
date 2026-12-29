package config

import (
	"strings"

	"github.com/onmk613/kphase/internal/constants"
)

// versionInputBody 返回去掉可选前导 v/V 的版本主体。版本覆盖输入允许用户
// 带或不带 v；摘要等只关心规范化的主体，避免同一版本的两种写法产生假漂移。
func versionInputBody(raw string) string {
	body := strings.TrimSpace(raw)
	if strings.HasPrefix(body, "v") || strings.HasPrefix(body, "V") {
		body = body[1:]
	}
	return body
}

// VersionOverrides 把各组件下的版本覆盖收集成“组件名 -> 版本”。
// kubernetesVersion 是 k8s 组件的唯一入口：非空时展开成全部 k8s 组件；
// 其它组件只能覆盖自己的 Version 字段。k8s 组件的整组、同版本规则由
// bom.WithVersionOverrides 校验；版本范围不限制。
func (c *Cluster) VersionOverrides() map[string]string {
	if c == nil {
		return nil
	}
	out := map[string]string{}
	add := func(name, raw string) {
		if version := strings.TrimSpace(raw); version != "" {
			out[name] = version
		}
	}
	add("containerd", c.Worker.Runtime.Containerd.Version)
	add("runc", c.Worker.Runtime.Runc.Version)
	add("cni-plugins", c.Worker.Runtime.CNIPlugins.Version)
	add("pause", c.Worker.Runtime.Pause.Version)
	if !c.ControlPlane.Etcd.IsExternal() {
		add("etcd", c.ControlPlane.Etcd.Local.Version)
	}
	add("kube-router", c.Cluster.Network.KubeRouter.Version)
	add("coredns", c.Addons.CoreDNS.Version)
	if c.ControlPlane.KubeVIP != nil {
		add("kube-vip", c.ControlPlane.KubeVIP.Version)
	}
	if version := strings.TrimSpace(c.KubernetesVersion); version != "" {
		for _, name := range constants.KubernetesComponentNames() {
			out[name] = version
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
