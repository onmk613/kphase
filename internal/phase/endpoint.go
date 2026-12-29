package phase

import (
	"fmt"

	"github.com/onmk613/kphase/internal/constants"
)

// LocalAPIEndpoint 返回本机 apiserver 入口 URL：master 组件直连本机
// kube-apiserver，端口跟随 controlPlane.apiServer.port。worker 不使用它
// （worker 走 controlPlane.endpoint / kube-vip VIP）；无可用集群入口时
// kubeconfig 阶段才退回这里。
func LocalAPIEndpoint(c *Context) string {
	port := constants.APIServerPort
	if c != nil && c.Cluster != nil {
		port = c.Cluster.APIServerPort()
	}
	return fmt.Sprintf("https://127.0.0.1:%d", port)
}
