package network

import (
	"fmt"

	"github.com/onmk613/kphase/internal/profile"
	"github.com/onmk613/kphase/internal/render"
)

// KubeRouterCNIConfigFileName 是 kube-router 自己生成的 CNI conflist 文件名。
// 含 plugins 列表的 CNI 配置必须使用 .conflist 扩展名，否则 containerd 的
// libcni 会按单插件 .conf 解析。
const KubeRouterCNIConfigFileName = "10-kuberouter.conflist"

// kubeRouterCNIConfigTemplate 渲染交给 kube-router 的 CNI 基础模板。
// kphase 不写 /etc/cni/net.d；kube-router 读取该模板后填入本节点 PodCIDR/MTU
// 并写出最终 conflist。
func kubeRouterCNIConfigTemplate(c *render.Context) (string, error) {
	p, err := render.LoadProfile(c)
	if err != nil {
		return "", err
	}
	mtu := 0
	if c != nil && c.Cluster != nil {
		mtu = c.Cluster.Cluster.Network.KubeRouter.MTU
	}
	rendered, err := p.RenderTemplate(profile.TmplKubeRouterCNIConfig, profile.KubeRouterCNIData{
		Name: "kphase",
		MTU:  mtu,
	})
	if err != nil {
		return "", fmt.Errorf("failed to render kube-router CNI template: %w", err)
	}
	return rendered, nil
}
