package phase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/output"
)

// ErrNoClusterClient 表示集群级 phase 拿不到 Kubernetes 客户端。
// 它是"还没到那一步"与"配置缺失"的统一错误：install 会惰性构造客户端，
// 因此在 admin.conf 尚未生成之前调用就会看到它。
var ErrNoClusterClient = errors.New("missing Kubernetes client (requires admin kubeconfig on a master)")

// PendingAcknowledger 由 phase 实现：Run 已经向用户解释过未收敛的具体原因时，
// runner 不再追加通用的“执行后仍未收敛”警告，避免同一个问题打印两条。
type PendingAcknowledger interface {
	PendingAcknowledged() bool
}

// Context 是一个 phase 可能需要的全部内容。节点身份通过 Node/Host 暴露。
type Context struct {
	// Cluster 是本节点所遵循的集群配置。
	Cluster *clusterconfig.Cluster
	// ClusterID 是集群不可变的标识。
	ClusterID string
	// Node 是本节点身份（/usr/local/kphase/node.yaml）；节点注册之前可能为 nil，
	// 此时 phase 必须依赖 Host。
	Node *clusterconfig.NodeConfig
	// Host 是本节点在集群配置中的条目。
	Host *clusterconfig.Host
	// NodeNameValue 是本机实际的 Kubernetes NodeName；为空时按 Node/Host 推导。
	NodeNameValue string
	// IsInitNode 表示本节点本次是否执行显式的 kphase init。
	IsInitNode bool
	// IsJoinNode 表示本节点本次是否执行 kphase join。join 不应用集群级
	// network/addon 对象：这些对象由首次 init 建立，之后只在 master 的
	// node repair 中收敛，避免加入者用本地 cluster.yaml 覆盖集群现状。
	IsJoinNode bool
	// Client 是集群级操作（cluster-init、节点状态上报）使用的 Kubernetes 客户端。
	// 本机 phase 不应需要它：本机操作不依赖 apiserver，这也是"守护而非替代"的前提。
	Client kubernetes.Interface
	// ClientFunc 惰性解析集群客户端；见 KubeClient。
	// install 必须用它：同一个 phase 序列里，kubeconfig phase 才写出
	// admin.conf，cluster-init/mark-control-plane 在那之后才能读到凭据，
	// 因此在决定计划时无法提前构造客户端。
	ClientFunc func() (kubernetes.Interface, error)
	// JoinSecret 是 join 凭证（由 `kphase token create` 打印的命令参数构造），
	// 仅在加入节点上运行 `install` 期间存在。worker 需要它的 bootstrap token
	// 来写 bootstrap-kubelet.conf；其他任何东西都不得依赖它。
	JoinSecret *clusterconfig.JoinSecret
	// BOM 是内嵌的物料清单。
	BOM *bom.BOM
	// Paths 解析所有约定路径（生产环境中 Root 为空）。
	Paths constants.Paths
	// Release 是正在运行的 kphase 版本，例如 vX.Y.Z-kp.N.M。仅用于展示与
	// 渲染记录，不决定物料目录。
	Release string
	// MaterialKey 是本次使用的物料身份（见 internal/material）：默认物料是
	// 物料线 v<k8s>-kp.<N>，站点物料是 v<k8s>-x-<hash>。物料目录按它定位。
	MaterialKey string
	// PreviousRelease 是本机 node.yaml 记录的安装 release；非空且与 Release 不同
	// 表示这是一次 release 变化——组件二进制变了但 unit/清单内容可能没变，
	// 各 phase 必须据此重启服务，否则 Check 会把"配置未变"误判为已完成。
	PreviousRelease string
	// DryRun 让 phase 只报告将要做什么，而不改动主机。
	DryRun bool
	// Report 接收进度消息。
	Report output.Reporter
	// Now 返回当前时间（可注入）。
	Now func() time.Time
}

// ReleaseChanged 报告本次运行是否在替换已安装的 release。
// 二进制会随 release 变化而 unit/配置未必变化，相关 phase 必须据此重启组件。
func ReleaseChanged(c *Context) bool {
	return c != nil && c.PreviousRelease != "" && c.PreviousRelease != c.Material()
}

// Material 返回物料身份 key；未显式设置时退回 Release（兼容旧测试/调用方）。
func (c *Context) Material() string {
	if c == nil {
		return ""
	}
	if c.MaterialKey != "" {
		return c.MaterialKey
	}
	return c.Release
}

// Reporter 返回一个非 nil 的 reporter。
func (c *Context) Reporter() output.Reporter {
	if c.Report == nil {
		return output.Discard()
	}
	return c.Report
}

// KubeClient 返回集群级 phase 使用的客户端。
// 解析顺序（唯一实现，所有集群级 phase 都用它，避免各自判断）：
// 1. 显式注入的 Client（install/join 的 phase、`network install`）；
// 2. ClientFunc 惰性构造（install 在控制面起来之后才读 admin.conf）；
// 3. 都没有时返回 ErrNoClusterClient。
func (c *Context) KubeClient() (kubernetes.Interface, error) {
	if c == nil {
		return nil, ErrNoClusterClient
	}
	if c.Client != nil {
		return c.Client, nil
	}
	if c.ClientFunc != nil {
		client, err := c.ClientFunc()
		if err != nil {
			return nil, err
		}
		if client != nil {
			// 缓存惰性解析结果：install 的多个 phase（以及收尾写 desired）
			// 共用同一个客户端，避免重复读 kubeconfig，也避免出现
			// “ClientFunc 被调用两次”的不一致。
			c.Client = client
			return client, nil
		}
	}
	return nil, ErrNoClusterClient
}

// Clock 返回一个非 nil 的时钟。
func (c *Context) Clock() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

// Self 返回本节点在集群配置中的条目（如果存在）。
func (c *Context) Self() (*clusterconfig.Host, bool) {
	if c.Host != nil {
		return c.Host, true
	}
	if c.Cluster == nil {
		return nil, false
	}
	name := c.ConfigName()
	if name == "" {
		return nil, false
	}
	h, ok := c.Cluster.Cluster.Hosts.FindHost(name)
	return h, ok
}

// NodeName 返回本机实际的 Kubernetes NodeName（kubelet/etcd/证书 CN）。
func (c *Context) NodeName() string {
	return clusterconfig.NodeNameOf(c.NodeNameValue, c.Node, c.Host)
}

// RenderContext 把 phase 上下文转换为 render 上下文。
// 所有 phase 共用这一份映射：render.Context 新增字段时只改这里。
func (c *Context) RenderContext() *render.Context {
	if c == nil {
		return nil
	}
	return &render.Context{
		Cluster:       c.Cluster,
		Host:          c.Host,
		Node:          c.Node,
		IsInitNode:    c.IsInitNode,
		NodeNameValue: c.NodeName(),
		BOM:           c.BOM,
		Paths:         c.Paths,
		Release:       c.Release,
		ClusterID:     c.ClusterID,
	}
}

// PreviousSpec 读取上一次 install 写入的 desired 快照。
// 读不到或快照损坏时返回 nil（按首次安装处理），不把错误变成阻断：
// 续跑的主路径是各 phase 的 Check，而不是这份快照。
func (c *Context) PreviousSpec() *render.Spec {
	if c == nil {
		return nil
	}
	spec, err := render.NewStore(c.Paths).Restore()
	if err != nil {
		return nil
	}
	return spec
}

// ConfigName 返回本机在 cluster.yaml 中的身份键。
func (c *Context) ConfigName() string {
	if c.Host != nil {
		return c.Host.Name
	}
	if c.Node != nil {
		if c.Node.HostName != "" {
			return c.Node.HostName
		}
		return c.Node.NodeName
	}
	return ""
}

// IsMaster 表示本节点是否运行控制面。
func (c *Context) IsMaster() bool {
	if h, ok := c.Self(); ok {
		return h.IsMaster()
	}
	return false
}

// DesiredSpec 按默认 builders 渲染本节点的期望状态。
// 多个 render 型 phase 共用这一份接线，避免各写一份。
func DesiredSpec(c *Context) (*render.Spec, error) {
	return render.Render(c.RenderContext(), render.DefaultBuilders()...)
}

// Phase 是一个可独立执行的步骤。
// 这里把 `n *clusterconfig.NodeConfig` 收进 *Context：
// 渲染一个节点需要 cluster.yaml、BOM、路径和生成号，只传 node.yaml 不够。
type Phase interface {
	// Name 是 phase 的名称。
	Name() string
	// Applies 表示该 phase 是否与本节点相关。
	Applies(c *Context) bool
	// Check 表示该 phase 是否已完成（幂等）。
	Check(ctx context.Context, c *Context) (bool, error)
	// Run 执行该 phase。
	Run(ctx context.Context, c *Context) error
}

// DryRunDescriber 是可选接口：让 phase 在 --dry-run 下给出比"需要执行"更具体的
// 只读预览（例如 preflight 列出将要检查的项）。
//
// Runner 在 DryRun 下只执行 Check、从不调用 Run，因此 Run 内部的 c.DryRun 分支
// 永远不会执行；需要预览的 phase 应实现本接口，而不是在 Run 里判断 DryRun。
type DryRunDescriber interface {
	// DescribeDryRun 返回将要执行的只读描述行；error 只告警、不中断 dry-run。
	DescribeDryRun(ctx context.Context, c *Context) ([]string, error)
}

// Result 是一次 phase 执行的结果。
type Result struct {
	Name    string
	Applies bool // 不适用时为 false；此时 Done/Err 均为零值
	Done    bool // Check 报告该 phase 已完成
	Err     error
	// Pending 表示 Run 成功、但事后 Check 仍认为未收敛（例如 Deployment 还在滚动）。
	// 它不是失败，但必须让操作者看到；下一次 repair 会继续。
	Pending  bool
	Duration time.Duration
}

// Summary 汇总一次 phase 运行的结果。
type Summary struct {
	Results []Result
	// Failed 是第一个失败的 phase（如果有）。
	Failed string
	// Pending 是 Run 成功但尚未收敛的 phase。
	Pending []string
}

// OK 表示是否所有 phase 都成功。
func (s Summary) OK() bool { return s.Failed == "" }

// Error 返回描述失败 phase 的错误。
func (s Summary) Error() error {
	if s.OK() {
		return nil
	}
	for _, r := range s.Results {
		if r.Name == s.Failed && r.Err != nil {
			return fmt.Errorf("phase %s failed: %w", r.Name, r.Err)
		}
	}
	return fmt.Errorf("phase %s failed", s.Failed)
}

// Applied 返回真正执行了工作的 phase 名。
func (s Summary) Applied() []string {
	var out []string
	for _, r := range s.Results {
		if r.Applies && !r.Done && r.Err == nil {
			out = append(out, r.Name)
		}
	}
	return out
}

// Unchanged 返回检查已通过、本次无需改动的 phase 数量。
func (s Summary) Unchanged() int {
	n := 0
	for _, r := range s.Results {
		if r.Applies && r.Done && r.Err == nil {
			n++
		}
	}
	return n
}
