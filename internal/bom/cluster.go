package bom

import clusterconfig "github.com/onmk613/kphase/internal/config"

// ApplyClusterOverrides 把集群配置里的版本/镜像覆盖应用到 BOM。
// 这是一处实现：pack 与节点侧命令都经过它，避免两边对“哪些字段能覆盖”
// 各自解释一遍。cluster 为 nil 时原样返回 base。
func ApplyClusterOverrides(base *BOM, cluster *clusterconfig.Cluster, warn func(string)) (*BOM, error) {
	if cluster == nil {
		return base, nil
	}
	return ApplyOverrides(base, cluster.VersionOverrides(), cluster.ImageOverrides(), warn)
}
