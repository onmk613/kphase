package clusterinit

import (
	"context"
	"fmt"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/onmk613/kphase/internal/clusterops"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `cluster-init` phase 的名称。
const PhaseName = "cluster-init"

func init() { phase.MustRegister(&Phase{}) }

// Phase 在初始化节点上创建集群级资源。
type Phase struct {
	// Client 是测试可注入的管理客户端；install 通过 phase.Context.ClientFunc
	// 惰性提供（/etc/kubernetes/admin.conf，必要时 super-admin.conf）。
	Client kubernetes.Interface
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否需要收敛集群级资源。
//
// 除了初始化节点，已安装的 master 也要跑：中途失败的安装会留下
// “节点已装、集群级资源缺失”，`node repair` 必须能补回 RBAC、cluster-info
// 与 kphase-cluster 状态。
//
// 要求 clusterID 非空：它来自 node.yaml，是集群身份的唯一依据；空值会把
// kphase-cluster ConfigMap 写成空身份，比不修更糟。worker 不跑（由 master 维护）。
func (p *Phase) Applies(c *phase.Context) bool {
	if c == nil {
		return false
	}
	if c.IsInitNode {
		return true
	}
	return c.IsMaster() && c.ClusterID != ""
}

// client 返回注入的客户端，未注入时回退到 phase 上下文的客户端。
// 引导写入必须优先用 super-admin.conf（O=system:masters）：kphase-admin 能用的
// `kphase:cluster-admins → cluster-admin` 绑定正是**本 phase 创建**的，用 admin.conf
// 会在绑定生效前就 403（真机实测：kphase-admin 此时还没有任何权限）。
// super-admin.conf 不存在时（显式注入、或外部 CA 场景）退回 phase 上下文的客户端。
func (p *Phase) client(c *phase.Context) (kubernetes.Interface, error) {
	if p.Client != nil {
		return p.Client, nil
	}
	if cli, err := superAdminClient(c); err != nil {
		return nil, err
	} else if cli != nil {
		return cli, nil
	}
	client, err := c.KubeClient()
	if err != nil {
		return nil, fmt.Errorf("cluster-init: %w", err)
	}
	return client, nil
}

// superAdminClient 用 super-admin.conf 构造 system:masters 客户端；
// 文件不存在时返回 (nil, nil)，由调用方回退。
func superAdminClient(c *phase.Context) (kubernetes.Interface, error) {
	if c == nil {
		return nil, nil
	}
	path := c.Paths.KubeconfigPath(constants.SuperAdminKubeconfigName)
	if !fsutil.FileExists(path) {
		return nil, nil
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		return nil, fmt.Errorf("cluster-init: failed to read %s: %w", path, err)
	}
	cli, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("cluster-init: failed to build client from %s: %w", path, err)
	}
	return cli, nil
}

// resources 渲染资源集合。
func (p *Phase) resources(c *phase.Context) (*clusterops.ResourceSet, error) {
	if c.Cluster == nil {
		return nil, fmt.Errorf("cluster-init: cluster configuration is missing")
	}
	// clusterID 总是随 cluster-info 渲染：已安装 master 的 repair 也要校验并在
	// 缺失时恢复这个不可变键，而不只是 init 节点。
	return clusterops.Build(clusterops.Options{
		Cluster:   c.Cluster,
		ClusterID: c.ClusterID,
		Paths:     c.Paths,
	})
}

// Check 报告集群级资源是否已存在。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	rs, err := p.resources(c)
	if err != nil {
		return false, err
	}
	client, err := p.client(c)
	if err != nil {
		return false, err
	}
	return rs.Check(ctx, client)
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览将要创建/更新的集群级对象。
// 已存在且一致的对象不列出。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	rs, err := p.resources(c)
	if err != nil {
		return nil, err
	}
	client, err := p.client(c)
	if err != nil {
		return nil, err
	}
	lines := []string{fmt.Sprintf("will converge %d cluster-level objects (%s)", len(rs.Names()), rs.Summary())}
	for _, name := range rs.Names() {
		lines = append(lines, "  "+name)
	}
	done, err := rs.Check(ctx, client)
	if err != nil {
		return nil, err
	}
	if done {
		lines = append(lines, "all objects match desired state")
	}
	return lines, nil
}

// Run 应用集群级资源并写入第一代配置。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	rs, err := p.resources(c)
	if err != nil {
		return err
	}
	client, err := p.client(c)
	if err != nil {
		return err
	}
	return rs.Apply(ctx, client, c.Reporter().Infof)
}
