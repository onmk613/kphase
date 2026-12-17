package phase

import (
	"fmt"

	"github.com/onmk613/kphase/internal/constants"
)

// LocalAPIEndpoint 返回本机 apiserver 入口 URL：master 是本机 apiserver，
// worker 是 local-proxy；端口跟随 controlPlane.apiServer.port。
//
// kubeconfig phase（本地入口/引导入口）与 kubelet phase（kubelet.conf 改指）
// 必须使用同一个口径，否则改端口后两处会指向不同地址。
func LocalAPIEndpoint(c *Context) string {
	port := constants.APIServerPort
	if c != nil && c.Cluster != nil {
		port = c.Cluster.APIServerPort()
	}
	return fmt.Sprintf("https://127.0.0.1:%d", port)
}
