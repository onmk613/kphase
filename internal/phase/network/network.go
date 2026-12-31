package network

import (
	"context"
	"fmt"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/clusterops"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/network"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
)

// PhaseName 是 `network` phase 的名字。
const PhaseName = "network"

func init() { phase.MustRegister(&Phase{WaitForReady: true}) }

// Phase 应用本节点的网络层。
type Phase struct {

	// Client 是集群级对象使用的 apiserver 客户端。
	Client kubernetes.Interface
	// Checker 是网络探测实现；nil 时使用本机实现。
	Checker NetworkChecker
	// WaitKnobs 控制等待网络组件健康的超时/间隔/时钟注入（见 phase.WaitKnobs）。
	phase.WaitKnobs
	// WaitForReady 在 Run 末尾等待网络组件健康；注册的 phase 开启。
	WaitForReady bool
	// pendingAcknowledged 表示 waitReady 已经向用户解释过未就绪原因。
	pendingAcknowledged bool
}

// NetworkChecker 是 Check 使用的可注入探测实现。
type NetworkChecker interface {
	// CheckHealth 探测每个健康端点。
	CheckHealth(ctx context.Context, healths []network.Health) error
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 实现 phase.Phase：网络层覆盖所有节点。
func (p *Phase) Applies(*phase.Context) bool { return true }

// kubeClient 返回集群级对象使用的客户端。
// 注入的 Client 优先（`node repair --kubeconfig` 与显式注入场景）；
// 否则走 phase.Context 的惰性解析（install 在控制面起来之后才读 admin.conf）。
func (p *Phase) kubeClient(c *phase.Context) (kubernetes.Interface, error) {
	if p.Client != nil {
		return p.Client, nil
	}
	return c.KubeClient()
}

// plan 渲染本节点的期望状态。
func (p *Phase) plan(c *phase.Context) (*network.Plan, error) {
	plan, err := network.Build(c.RenderContext())
	if err != nil {
		return nil, fmt.Errorf("failed to render desired network state: %w", err)
	}
	return plan, nil
}

// Check 报告网络层是否已应用且健康。
// 判据：
// 1. kube-router（20244）与 kube-proxy（10256）的健康端点可达；
// 2. master 上网络对象的期望状态与集群一致、无遗留对象。
// CNI 配置由网络插件自己维护，kphase 不检查也不管理 /etc/cni/net.d。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	plan, err := p.plan(c)
	if err != nil {
		return false, err
	}
	checker := p.checker()
	if err := checker.CheckHealth(ctx, plan.Healths); err != nil {
		c.Reporter().Debugf("network components not ready: %v", err)
		return false, nil
	}
	// join 只做本机网络组件的健康检查。集群级对象由首次 init 建立、之后
	// 只在 master 的 node repair 中收敛；加入者不能用本地 cluster.yaml
	// （可能还是旧版本）重写 kube-router/kube-proxy DaemonSet。
	if c.IsJoinNode {
		c.Reporter().Debugf("join does not apply cluster-level network objects; skipping object drift checks")
		return true, nil
	}
	// 集群级对象（kube-router/kube-proxy DaemonSet/ConfigMap/RBAC）只有 master 维护；
	// Check 必须同时比较健康、集群对象与已删除对象的残留。
	if host, ok := c.Self(); ok && host.IsMaster() {
		client, err := p.kubeClient(c)
		if err != nil {
			if len(plan.Objects) == 0 {
				// 没有对象要维护，也没有客户端可查残留；Check 已完成。
				return true, nil
			}
			c.Reporter().Debugf("network object check needs an apiserver client: %v", err)
			return false, nil
		}
		stale, err := p.staleObjects(ctx, client, plan.Objects)
		if err != nil {
			return false, err
		}
		if len(stale) > 0 {
			for _, obj := range stale {
				c.Reporter().Debugf("network object needs to be deleted: %s", obj.Ref())
			}
			return false, nil
		}
		drifted, err := clusterops.CheckAll(ctx, client, plan.Objects)
		if err != nil {
			return false, fmt.Errorf("failed to check network objects: %w", err)
		}
		for _, d := range drifted {
			c.Reporter().Debugf("network object needs to be updated: %s (%s)", d.Ref(), d.Reason)
		}
		if len(drifted) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览集群对象
// （将应用的、以及将删除的遗留对象）。不写 apiserver，也不涉及 CNI 文件。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	plan, err := p.plan(c)
	if err != nil {
		return nil, err
	}
	lines := []string{"CNI configuration is managed by the network plugin; kphase does not write /etc/cni/net.d"}
	if c.IsJoinNode {
		return append(lines, "join does not apply cluster-level network objects; init and master repair own them"), nil
	}
	host, _ := c.Self()
	if host != nil && host.IsMaster() {
		client, err := p.kubeClient(c)
		if err != nil {
			return append(lines, "no apiserver client; cannot preview cluster objects: "+err.Error()), nil
		}
		drifted, err := clusterops.CheckAll(ctx, client, plan.Objects)
		if err != nil {
			return append(lines, "cannot preview cluster objects: "+err.Error()), nil
		}
		for _, d := range drifted {
			lines = append(lines, fmt.Sprintf("will apply cluster object %s (%s)", d.Ref(), d.Reason))
		}
		stale, err := p.staleObjects(ctx, client, plan.Objects)
		if err != nil {
			return append(lines, "cannot preview stale objects: "+err.Error()), nil
		}
		for _, o := range stale {
			lines = append(lines, fmt.Sprintf("will delete stale cluster object %s", o.Ref()))
		}
	} else if len(plan.Objects) > 0 {
		lines = append(lines, fmt.Sprintf("this node is not a master: %d cluster-level objects are maintained by masters", len(plan.Objects)))
	}
	return lines, nil
}

// Run 应用本节点的网络层。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	plan, err := p.plan(c)
	if err != nil {
		return err
	}
	p.pendingAcknowledged = false

	if c.IsJoinNode {
		// join 不能用加入者本地的 cluster.yaml 重写集群级网络对象。
		// 健康检查（waitReady）仍保留：worker/混合节点加入后要等本机
		// kube-router/kube-proxy 就绪。
		c.Reporter().Debugf("join does not apply cluster-level network objects; skipping object reconciliation")
	} else {
		// 应用 CNI（kube-router）与 Service 代理（kube-proxy）对象，并删除
		// 上一代配置留下、当前不再需要的对象。
		if err := p.reconcileObjects(ctx, c, plan.Objects); err != nil {
			return err
		}
	}
	p.waitReady(ctx, c, plan)
	return nil
}

// DefaultReadyTimeout 是 init/join 收尾时等待本机网络组件健康的上限。
// 网络组件是 hostNetwork DaemonSet：对象 apply 之后 Pod 还要被调度、启动，
// 立刻做 post-check 必然把“正在启动”报成“未收敛”。init/join 等这一小段，
// 让安装输出反映真实结果；repair 不等，避免维护窗口里每个 phase 多花一分钟。
const DefaultReadyTimeout = 60 * time.Second

// waitReady 在 init/join 时等待 kube-router/kube-proxy 的本机健康端点。
// 超时不使 phase 失败：集群对象已经写入，下一次 repair/status 会继续收敛。
// 纯控制面 master 不跑 kubelet，本机不会有这些 DaemonSet Pod，直接跳过。
func (p *Phase) waitReady(ctx context.Context, c *phase.Context, plan *network.Plan) {
	p.pendingAcknowledged = false
	if !p.WaitForReady {
		return
	}
	host, ok := c.Self()
	if !ok || !host.IsWorker() || len(plan.Healths) == 0 {
		return
	}
	err := phase.Poll(ctx, p.PollOptions(c, DefaultReadyTimeout, 3*time.Second), func() (bool, error) {
		if err := p.checker().CheckHealth(ctx, plan.Healths); err != nil {
			return false, err
		}
		return true, nil
	})
	switch {
	case err == nil:
		c.Reporter().Infof("network components ready (%d healthy endpoints)", len(plan.Healths))
	case ctx.Err() != nil:
		return
	default:
		p.pendingAcknowledged = true
		c.Reporter().Warnf("network components not ready within %s (%v): cluster objects have been applied; check again later with `kphase status` or another repair",
			DefaultReadyTimeout, err)
	}
}

// PendingAcknowledged 实现 phase.PendingAcknowledger。
func (p *Phase) PendingAcknowledged() bool { return p.pendingAcknowledged }

// listManaged 按归属标签列出 kphase 管理的网络对象。
// 不再维护本地对象账本：对象自己带标签，prune 的依据在集群里，
// 节点重装/状态文件丢失都不会留下“记得删但不知道删什么”的死角。
func (p *Phase) listManaged(ctx context.Context, client kubernetes.Interface) ([]render.Object, error) {
	opts := metav1.ListOptions{LabelSelector: network.ManagedSelector()}
	var out []render.Object

	sas, err := client.CoreV1().ServiceAccounts(constants.KubeSystemNamespace).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range sas.Items {
		out = append(out, render.NewClusterObject("ServiceAccount", constants.KubeSystemNamespace, sas.Items[i].Name, &sas.Items[i]))
	}
	cms, err := client.CoreV1().ConfigMaps(constants.KubeSystemNamespace).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range cms.Items {
		out = append(out, render.NewClusterObject("ConfigMap", constants.KubeSystemNamespace, cms.Items[i].Name, &cms.Items[i]))
	}
	dss, err := client.AppsV1().DaemonSets(constants.KubeSystemNamespace).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range dss.Items {
		out = append(out, render.NewClusterObject("DaemonSet", constants.KubeSystemNamespace, dss.Items[i].Name, &dss.Items[i]))
	}
	crs, err := client.RbacV1().ClusterRoles().List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range crs.Items {
		out = append(out, render.NewClusterObject("ClusterRole", "", crs.Items[i].Name, &crs.Items[i]))
	}
	crbs, err := client.RbacV1().ClusterRoleBindings().List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range crbs.Items {
		out = append(out, render.NewClusterObject("ClusterRoleBinding", "", crbs.Items[i].Name, &crbs.Items[i]))
	}
	return out, nil
}

// staleObjects 返回集群里带归属标签、但当前 plan 不再需要的对象。
func (p *Phase) staleObjects(ctx context.Context, client kubernetes.Interface, current []render.Object) ([]render.Object, error) {
	managed, err := p.listManaged(ctx, client)
	if err != nil {
		return nil, err
	}
	keep := make(map[string]bool, len(current))
	for _, o := range current {
		keep[o.Ref()] = true
	}
	var out []render.Object
	for _, o := range managed {
		if !keep[o.Ref()] {
			out = append(out, o)
		}
	}
	return out, nil
}

// reconcileObjects 应用当前对象，并按标签删除上一代残留。
func (p *Phase) reconcileObjects(ctx context.Context, c *phase.Context, objects []render.Object) error {
	report := c.Reporter()
	if p.Client == nil && !c.IsMaster() {
		// 集群级对象由 master 维护；worker 上只有节点身份凭据，写 DaemonSet/RBAC
		// 必然被拒绝，因此明确跳过并说明原因。
		if len(objects) > 0 {
			report.Infof("this node is not a master: skipping %d cluster-level objects (%s), which are maintained by masters", len(objects), clusterops.JoinRefs(objects))
		}
		return nil
	}
	client, err := p.kubeClient(c)
	if err != nil {
		if len(objects) == 0 {
			// kubeRouter 与 kubeProxy 都关闭时没有对象要写；没有客户端也无法
			// 查询残留，交给有 admin 凭据的 master 处理。
			report.Debugf("no cluster-level objects to apply; skipping network object cleanup: %v", err)
			return nil
		}
		return fmt.Errorf(
			"the network layer needs cluster-level objects (%s), but no apiserver client is available (%v); run on a master with an admin kubeconfig (for example, kphase node repair --kubeconfig /etc/kubernetes/admin.conf)",
			clusterops.JoinRefs(objects), err)
	}
	stale, err := p.staleObjects(ctx, client, objects)
	if err != nil {
		return fmt.Errorf("failed to list network objects managed by kphase: %w", err)
	}
	for _, o := range objects {
		changed, err := clusterops.Apply(ctx, client, o)
		if err != nil {
			return fmt.Errorf("failed to apply cluster object %s: %w", o.Ref(), err)
		}
		if changed {
			report.Infof("applied cluster object %s", o.Ref())
		} else {
			report.Debugf("cluster object %s is up to date", o.Ref())
		}
	}
	// 删除顺序：先删工作负载（DaemonSet），再删配置/服务账号，最后删 RBAC——
	// 正在终止的 Pod 仍需要它们的 RBAC 与 ConfigMap 才能干净退出。
	// listManaged 按类型分批列出，不能依赖它的顺序，这里按 kind 显式排序。
	slices.SortStableFunc(stale, func(a, b render.Object) int {
		return deleteRank(a.Kind()) - deleteRank(b.Kind())
	})
	for _, o := range stale {
		if err := clusterops.Delete(ctx, client, o); err != nil {
			return fmt.Errorf("failed to delete stale cluster object %s: %w", o.Ref(), err)
		}
		report.Infof("deleted stale cluster object %s", o.Ref())
	}
	return nil
}

// deleteRank 给遗留对象的删除顺序排序：数值小的先删。
func deleteRank(kind string) int {
	switch kind {
	case "DaemonSet", "Deployment":
		return 0
	case "ConfigMap", "Service", "ServiceAccount":
		return 1
	case "ClusterRoleBinding", "RoleBinding":
		return 2
	case "ClusterRole", "Role":
		return 3
	default:
		return 1
	}
}

// checker 返回可注入的探测实现。
func (p *Phase) checker() NetworkChecker {
	if p.Checker != nil {
		return p.Checker
	}
	return &defaultChecker{}
}

// defaultChecker 是生产环境的探测实现。
type defaultChecker struct{}

// CheckHealth 实现 NetworkChecker。
func (d *defaultChecker) CheckHealth(ctx context.Context, healths []network.Health) error {
	if len(healths) == 0 {
		return nil
	}
	checker := controlplane.NewHTTPChecker()
	for _, h := range healths {
		err := checker.Check(ctx, controlplane.HealthCheck{
			Scheme:  h.Scheme,
			Address: h.Address,
			Path:    h.Path,
		})
		if err != nil {
			return err
		}
	}
	return nil
}
