package join

import (
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/identity"
)

// identityFlags 是 join 的节点身份参数。v2 只允许为 cluster.hosts 中没有
// 条目的 worker 指定 --name/--address；角色、nodeName、labels/taints 等
// 只能来自 cluster.yaml。
type identityFlags struct {
	name    string
	address string
}

func (f identityFlags) any() bool {
	return strings.TrimSpace(f.name) != "" || strings.TrimSpace(f.address) != ""
}

// loadClusterForJoin 加载 join 用的 cluster.yaml 并确认本机身份。
// 所有节点都有 cluster.yaml；token 只承担引导令牌和 master 证书包解密，
// 不再携带配置快照或节点绑定。
func loadClusterForJoin(opts *options.GlobalOptions, join *clusterconfig.JoinSecret, id identityFlags) (*clusterconfig.Cluster, error) {
	if strings.TrimSpace(id.name) == "" && strings.TrimSpace(opts.Node) != "" {
		id.name = strings.TrimSpace(opts.Node)
	}
	if opts.ConfigPath == "" {
		if _, exists := opts.ClusterConfigPath(); !exists {
			return nil, fmt.Errorf("join 需要 cluster.yaml：请用 -f 指定配置文件")
		}
	}
	cluster, err := opts.LoadCluster()
	if err != nil {
		return nil, err
	}
	if id.any() {
		cluster, err = applyJoinIdentity(cluster, join.Role, id)
		if err != nil {
			return nil, err
		}
		if name := strings.TrimSpace(id.name); name != "" {
			opts.Node = name
		}
		return cluster, nil
	}

	// 没有显式身份：若本机地址没有匹配任何 cluster.hosts 条目，worker join
	// 生成默认身份（hostname + 首个候选本机地址）并写入本次配置。此 host 会在
	// 成功安装后随 cluster.yaml 缓存落盘，后续 node repair 直接使用。
	if join.Role == clusterconfig.RoleWorker {
		host, err := identity.DefaultWorkerHost(cluster)
		if err != nil {
			return nil, err
		}
		if host != nil {
			cluster.Cluster.Hosts = append(cluster.Cluster.Hosts, *host)
			cluster, err = finalizeJoinCluster(cluster, host.Name)
			if err != nil {
				return nil, err
			}
			opts.Node = host.Name
		}
	}
	return cluster, nil
}

// applyJoinIdentity 应用显式 --name/--address：
//   - 指向已有 host 时必须与文件中的地址一致，不修改文件中的角色/labels；
//   - 只能新增 worker（master 必须在 cluster.yaml 中预先声明）；
//   - 新增 worker 必须给 --address。
func applyJoinIdentity(cluster *clusterconfig.Cluster, tokenRole clusterconfig.Role, id identityFlags) (*clusterconfig.Cluster, error) {
	if cluster == nil {
		return nil, fmt.Errorf("join: 集群配置为空")
	}
	if !id.any() {
		return cluster, nil
	}
	name := strings.TrimSpace(id.name)
	address := strings.TrimSpace(id.address)
	if name == "" && address != "" {
		var matched []string
		for _, host := range cluster.Cluster.Hosts {
			for _, candidate := range host.AllAddresses() {
				if strings.TrimSpace(candidate) == address {
					matched = append(matched, host.Name)
				}
			}
		}
		if len(matched) != 1 {
			return nil, fmt.Errorf("地址 %s 在 cluster.yaml 中没有唯一匹配的节点；请同时用 --name 指定新 worker 名或核对地址", address)
		}
		name = matched[0]
	}
	if name == "" {
		return nil, fmt.Errorf("join: --address 未匹配到现有节点，新增 worker 需要同时给 --name")
	}
	if existing, ok := cluster.Cluster.Hosts.FindHost(name); ok {
		if address != "" && strings.TrimSpace(existing.Address) != address {
			return nil, fmt.Errorf("--address %s 与 cluster.yaml 中节点 %s 的地址 %s 不一致；请修改 cluster.yaml 后再 join", address, name, existing.Address)
		}
		return finalizeJoinCluster(cluster, name)
	}
	if tokenRole != clusterconfig.RoleWorker {
		return nil, fmt.Errorf("master 节点 %s 必须预先在 cluster.yaml 的 cluster.hosts 中定义（含 master 角色）；不能用 --name/--address 动态新增", name)
	}
	if address == "" {
		return nil, fmt.Errorf("新 worker %s 需要 --address", name)
	}
	cluster.Cluster.Hosts = append(cluster.Cluster.Hosts, clusterconfig.Host{
		Name: name, Address: address, Roles: []clusterconfig.Role{clusterconfig.RoleWorker},
	})
	return finalizeJoinCluster(cluster, name)
}

func finalizeJoinCluster(cluster *clusterconfig.Cluster, name string) (*clusterconfig.Cluster, error) {
	clusterconfig.SetDefaults(cluster)
	res := clusterconfig.Validate(cluster)
	if err := res.Err(); err != nil {
		return nil, fmt.Errorf("join 身份配置不合法: %w", err)
	}
	cluster.Warnings = append([]string(nil), res.Warnings...)
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("join: 节点名为空")
	}
	return cluster, nil
}
