package initcmd

import (
	"fmt"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
)

// loadInitCluster 加载 init 的 cluster.yaml。init 只从文件读取配置：节点身份、
// master 拓扑和其它设置全部由这一份文件决定，不再有 flag 构造的替代路径。
func loadInitCluster(opts *options.GlobalOptions) (*clusterconfig.Cluster, error) {
	if opts.ConfigPath == "" {
		if _, exists := opts.ClusterConfigPath(); !exists {
			return nil, fmt.Errorf("init requires cluster.yaml: specify it with -f, or generate a template with `kphase config default` first")
		}
	}
	return opts.LoadCluster()
}
