package reset

import (
	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/identity"
)

// dataDirSkips 是本机角色/etcd 模式下应跳过清理的数据目录。
type dataDirSkips struct {
	Kubelet    bool
	Etcd       bool
	Containerd bool
}

// dataDirSkipsFor 用已安装的 node.yaml 角色（缺失时按身份解析）决定哪些
// 数据目录在本机从未生效。配置里仍可能有被忽略字段（external etcd 下的
// local.dataDir、纯 master 配置里的 worker.*），reset 不能拿它们当删除目标。
//
// 拿不到角色时保留旧行为（不跳过）：此时没有足够信息证明该目录未使用，
// 与“看到 node.yaml 记录的角色后不再删不生效目录”的安全改进并不冲突。
func dataDirSkipsFor(cluster *clusterconfig.Cluster, opts *options.GlobalOptions) dataDirSkips {
	if cluster == nil {
		return dataDirSkips{}
	}
	var roles []clusterconfig.Role
	if node, err := identity.NewStore(opts.Paths().Kphase()).Load(); err == nil && node != nil {
		roles = node.Roles
	}
	if len(roles) == 0 {
		// 部分安装可能还没有 node.yaml；用与 install 相同的身份解析。
		res, err := (&identity.Resolver{NodeConfigPath: opts.Paths().NodeConfig()}).
			Resolve(cluster, opts.Node, opts.AllowAddressMismatch)
		if err == nil && res != nil && res.Host != nil {
			roles = res.Host.Roles
		}
	}
	if len(roles) == 0 {
		return dataDirSkips{}
	}
	usage := cluster.EffectiveDataDirs(roles)
	return dataDirSkips{
		Kubelet:    !usage.KubeletUsed,
		Etcd:       !usage.EtcdUsed,
		Containerd: !usage.ContainerdUsed,
	}
}
