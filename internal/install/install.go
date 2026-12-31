package install

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/phase"
	renderpkg "github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// Action 是 install 在本节点上决定执行的动作。
type Action string

// Actions 列出全部动作取值。
const (
	// ActionInit 在初始化节点上引导一个全新集群。
	ActionInit Action = "init"
	// ActionJoin 加入已有集群。
	ActionJoin Action = "join"
	// ActionSync 修复已安装节点（幂等重跑）。
	ActionSync Action = "sync"
)

// Options 是一次 install 运行的输入。
type Options struct {
	// Cluster 是期望的集群配置。
	Cluster *clusterconfig.Cluster
	// ClusterID 是不可变的集群身份。全新的 init 运行中为空（由编排层生成）。
	ClusterID string
	// Release 是正在运行的 kphase 版本，仅用于展示与 node.yaml 记录。
	Release string
	// MaterialKey 是本次使用的物料身份（见 internal/material）。为空时由
	// defaults() 按本机平台从 BOM 计算。
	MaterialKey string
	// JoinSecret 是 join 凭证（加入节点时必填）。
	JoinSecret *clusterconfig.JoinSecret
	// PreferredEndpoint 是 `join <endpoint>` 显式给出的入口。
	// 非空时 joinEndpoints 把它排在最前面。
	PreferredEndpoint string
	// Node 强制指定节点身份。
	Node string
	// AllowAddressMismatch 接受非本机地址（NAT）并覆盖身份解析的拒绝判定。
	AllowAddressMismatch bool
	// ReplacePKI 允许 join 用集群证书包覆盖本机已有的、不同的 CA 私钥
	// （等价于重建本机 PKI，会让本机已签发的证书失效）。
	ReplacePKI bool
	// RebindIdentity 允许 --node 与本机 node.yaml 不一致时改写身份文件
	// （节点在 cluster.yaml 里改名后的迁移路径）。
	RebindIdentity bool
	// AllowReleaseMismatch 允许用不同物料（material key 变化）的 kphase 修复
	// 已安装节点。默认拒绝：不同物料的渲染契约可能不同，半修比不修更危险。
	// 与 kphase 自身的 release 版本无关：同一物料线的修订不需要它。
	AllowReleaseMismatch bool
	// PreviousRelease 是本机 node.yaml 记录的旧物料身份（material key）。非空且与
	// MaterialKey 不同表示"物料变了、组件二进制变了"：RunPlan 把它传给
	// phase.Context.PreviousRelease，各 phase 据此在配置未变时仍重启服务。
	// 只升级 kphase 自身（同一物料线的新修订）不填，组件不重启。
	PreviousRelease string
	// Diff 只打印受管文件与期望状态的差异，不做任何变更
	// （`kphase node repair --diff`）。
	Diff bool
	// DiffExitCode 让 --diff 在发现差异时返回非 0（CLI 的 --exit-code）。
	DiffExitCode bool
	// Timeout 限制整轮动作的时长；0 表示不限制（phase 内部超时仍然生效）。
	Timeout time.Duration
	// ForceInit 允许在可能残留旧数据的节点上执行初始化。
	ForceInit bool
	// ForceAction 跳过自动 init/join 判定，直接执行指定的动作。`kphase init` /
	// `kphase join` 用它把"显式拆分"落实到同一条执行路径上，避免两条代码路径
	// 产生行为差异。
	ForceAction Action
	// Only 把动作限制在本机计划内的这些 phase（`kphase node repair --only`）。
	// 只对 ActionSync 生效：init/join 的 phase 顺序是安装契约，少跑一步会留下
	// 半装节点。空表示按动作的全集执行。
	Only []string
	// DryRun 只报告计划而不执行。
	DryRun bool
	// Wait 限制加入节点上"等待集群出现"循环的时长。
	Wait time.Duration
	// Paths 解析所有约定路径。
	Paths constants.Paths
	// BOM 是内嵌的物料清单。
	BOM *bom.BOM
	// Report 接收进度消息。
	Report output.Reporter
	// Now 可注入；nil 用 time.Now。
	Now func() time.Time

	// Resolver 可注入；为 nil 时构造默认实现。
	Resolver *identity.Resolver
	// ClientFunc 惰性构造集群级 phase 使用的集群客户端。
	// 为什么需要它：install 是一条 phase 流水线，admin.conf 由 kubeconfig phase
	// 写出，因此在决定计划时构造客户端必然失败；ClientFunc 让 phase 在真正
	// 需要时（控制面起来之后）才读凭据。
	ClientFunc func() (kubernetes.Interface, error)
	// Registry 保存可用的 phase；为 nil 时使用 phase.Default。
	Registry *phase.Registry
	// Sleep 可在加入等待循环中注入。
	Sleep func(time.Duration)
	// ClientFactory 构造 join 交换使用的引导令牌客户端；为 nil 时构造一个使用
	// Insecure TLS 的客户端（此时尚未信任 CA）。
	ClientFactory func(token bootstrap.Token) (kubernetes.Interface, error)
}

// Plan 是 install 为本节点做出的判定。
type Plan struct {
	// Action 取 init、join 或 sync。
	Action Action
	// NodeName 是实际的 Kubernetes NodeName（kubelet/etcd/证书 CN）。
	NodeName string
	// ConfigName 是节点在 cluster.yaml 中的身份键（Host.Name）。
	ConfigName string
	// Address 是解析出的节点地址。
	Address string
	// Roles 是本节点的角色。
	Roles []clusterconfig.Role
	// IsMaster 表示本节点是否运行控制面。
	IsMaster bool
	// Phases 是要执行的 phase 名称有序列表。
	Phases []string
	// Reasons 解释判定理由（中文，直接可打印）。
	Reasons []string
	// Warnings 列出非致命发现。
	Warnings []string
	// resolved 是 Decide 已经完成的本机身份解析结果。Run 直接复用，
	// 不二次枚举网卡（二次解析既慢，又会把错误静默吞掉）。
	resolved *identity.Result
	// host 是解析出的本机 host 条目；forcedPlan 用它选 phase 表。
	host *clusterconfig.Host
}

// ErrDiffFound 表示 --diff --exit-code 发现了差异。
var ErrDiffFound = errors.New("managed files differ from the desired state")

// Result 是一次 install 运行的结果。
type Result struct {
	// Summary 是 phase runner 的摘要。
	Summary phase.Summary
	// ClusterID 是运行结束后生效的集群身份。
	ClusterID string
	// NodeName 是本次安装最终确定的 Kubernetes NodeName（可能来自
	// --name/--address 解析，而不是调用方传入的 opts.Node）。
	NodeName string
}

// Decide 解析节点身份，并为调用方显式指定的动作（init/join/sync）构造计划。
// 不做"探测集群后自动判定"：那会让一次误跑变成对既有集群的写操作。
func Decide(_ context.Context, opts *Options) (*Plan, error) {
	plan, installedID, err := identityPlan(opts)
	if err != nil {
		return nil, err
	}
	// 动作必须由调用方显式指定（init/join/node repair）。kphase 不做
	// "探测集群后自动决定 init/join"：该路径没有任何 CLI 入口，且会把
	// 一次误跑变成对既有集群的写操作；需要时由运维显式选择命令。
	if opts.ForceAction == "" {
		return nil, fmt.Errorf("install: missing action (init/join/sync): the caller must specify one explicitly")
	}
	return forcedPlan(opts, plan, plan.host, installedID)
}

// identityPlan 补齐默认值并解析本机身份，返回尚未绑定动作的计划与
// node.yaml 记录的 clusterID（未安装时为空）。
func identityPlan(opts *Options) (*Plan, string, error) {
	opts.defaults()
	if opts.Cluster == nil {
		return nil, "", fmt.Errorf("install: missing cluster configuration")
	}
	if opts.BOM == nil {
		return nil, "", fmt.Errorf("install: missing BOM")
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = &identity.Resolver{NodeConfigPath: opts.Paths.NodeConfig()}
	}
	res, err := resolver.Resolve(opts.Cluster, opts.Node, opts.AllowAddressMismatch)
	if err != nil {
		return nil, "", err
	}
	// master 的审计策略文件是这台机器的本地文件：在第一个有副作用的 phase
	// 之前就校验并读取，不能等 cluster-init/render 才发现文件缺失。
	if res.Host != nil && res.Host.IsMaster() {
		if _, err := opts.Cluster.ControlPlane.Audit.EffectivePolicy(); err != nil {
			return nil, "", fmt.Errorf("invalid master-local audit policy: %w", err)
		}
	}
	return planFromResult(res)
}

// planFromResult 把已解析的本机身份转成尚未绑定动作的计划。
func planFromResult(res *identity.Result) (*Plan, string, error) {
	if res == nil {
		return nil, "", fmt.Errorf("install: cannot determine local identity")
	}
	host := res.Host
	if host == nil {
		return nil, "", fmt.Errorf("install: cannot find this machine in the cluster configuration (specify it with --node)")
	}

	plan := &Plan{
		NodeName:   res.NodeName(),
		ConfigName: host.Name,
		Address:    res.Address,
		Roles:      host.Roles,
		IsMaster:   host.IsMaster(),
		Warnings:   append([]string(nil), res.Warnings...),
		resolved:   res,
		host:       host,
	}
	installedID := ""
	if res.NodeConfig != nil {
		installedID = res.NodeConfig.ClusterID
	}
	return plan, installedID, nil
}

// RunPlan 执行 Decide 已经给出的计划。opts 必须已经过 Decide（defaults 已补齐）。
func RunPlan(ctx context.Context, opts *Options, plan *Plan) (*Result, error) {
	if opts == nil || plan == nil {
		return nil, fmt.Errorf("install: RunPlan requires options and a plan")
	}
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	if err := verifyMaterials(opts); err != nil {
		return nil, err
	}
	result := &Result{ClusterID: opts.ClusterID, NodeName: plan.NodeName}

	// init 节点在没有 clusterID 时生成一个：它是集群身份，之后不可变。
	// dry-run 不生成：预览不应产生新的集群身份。
	if plan.Action == ActionInit && opts.ClusterID == "" && !opts.DryRun {
		id, err := NewClusterID()
		if err != nil {
			return result, err
		}
		opts.ClusterID = id
		result.ClusterID = id
		opts.Report.Infof("generated cluster identity clusterID=%s", id)
	}

	pc := newPhaseContext(opts, plan, result)
	if opts.Node == "" {
		opts.Node = plan.ConfigName
	}
	// --diff 只看不写：在执行 phase、写快照之前返回。
	if opts.Diff {
		return result, runDiff(ctx, opts, pc, plan)
	}
	// --only 的 phase 必须真的适用于本机，否则 external etcd 的 master 上
	// `--only etcd` 会被静默跳过。
	if err := checkOnlyApplies(opts, pc, plan); err != nil {
		return result, err
	}

	// 加入者先取得集群密钥材料/CA，再执行本机 phase。
	if plan.Action == ActionJoin {
		if opts.DryRun {
			opts.Report.Infof("will run join preparation: %s", joinedPreparation(*plan))
		} else if err := opts.prepareJoin(ctx); err != nil {
			return result, err
		}
	}
	// 加入准备可能从 cluster-info/证书包拿到 clusterID；phase 上下文必须同步，
	// 否则 master join 的 cluster-init 会因 ClusterID 为空而跳过，desired 快照
	// 也会写成空身份。
	if opts.ClusterID != "" && pc.ClusterID == "" {
		pc.ClusterID = opts.ClusterID
		result.ClusterID = opts.ClusterID
	}

	if err := runPhases(ctx, opts, pc, plan, result); err != nil {
		return result, err
	}
	if err := commitInstall(ctx, opts, pc, plan); err != nil {
		return result, err
	}
	return result, nil
}

// newPhaseContext 把 install 输入映射为 phase 上下文，并回填已安装节点的
// clusterID 与 NodeName 等信息。
func newPhaseContext(opts *Options, plan *Plan, result *Result) *phase.Context {
	pc := &phase.Context{
		Cluster:       opts.Cluster,
		ClusterID:     opts.ClusterID,
		Host:          plan.host,
		NodeNameValue: plan.NodeName,
		IsInitNode:    plan.Action == ActionInit,
		IsJoinNode:    plan.Action == ActionJoin,
		BOM:           opts.BOM,
		Paths:         opts.Paths,
		Release:       opts.Release,
		MaterialKey:   opts.MaterialKey,
		// 跨物料修复（--allow-release-mismatch）填入旧物料的 material key：phase 据此在
		// "配置没变但物料/二进制变了"时仍然重启服务。
		PreviousRelease: opts.PreviousRelease,
		DryRun:          opts.DryRun,
		Report:          opts.Report,
		Now:             opts.Now,
		JoinSecret:      opts.JoinSecret,
		ClientFunc:      opts.ClientFunc,
	}
	if res := plan.resolved; res != nil && res.NodeConfig != nil {
		pc.Node = res.NodeConfig
		// 已安装节点的 clusterID 记在 node.yaml 里：调用方没传（sync / 幂等修复）
		// 时用它，否则 phase 会拿到空 ID，写回身份时还会把它清掉。
		if opts.ClusterID == "" {
			opts.ClusterID = res.NodeConfig.ClusterID
		}
		pc.ClusterID = opts.ClusterID
		result.ClusterID = opts.ClusterID
	}
	return pc
}

// checkOnlyApplies 确认 --only 选择的 phase 都适用于本机。
func checkOnlyApplies(opts *Options, pc *phase.Context, plan *Plan) error {
	if len(opts.Only) == 0 {
		return nil
	}
	reg := opts.registry()
	for _, name := range plan.Phases {
		p, ok := reg.Get(name)
		if ok && !p.Applies(pc) {
			return fmt.Errorf("phase %q does not apply to this machine (role/etcd mode mismatch); remove it from --only", name)
		}
	}
	return nil
}

// runPhases 检查 phase 注册完整性、落下安装记录并执行 phase 流水线。
func runPhases(ctx context.Context, opts *Options, pc *phase.Context, plan *Plan, result *Result) error {
	// 未实现的 phase 必须显式失败，而不是被静默跳过。
	missing := missingPhases(opts.registry(), plan.Phases)
	if len(missing) > 0 {
		return fmt.Errorf("the following phases are not registered; install cannot complete: %s (check that main.go's blank imports include the corresponding phase packages)",
			strings.Join(missing, ", "))
	}

	// init 在生成 clusterID 之后、第一个有副作用的 phase 之前落下“安装进行中”
	// 记录：之后即使 etcd 已有数据或 node.yaml 尚未写成，原命令也能凭匹配的
	// 记录续跑并复用同一个 clusterID，而不是被 residual etcd 拒绝或换新 ID。
	// dry-run 预览不是一次执行，不写记录。
	if !opts.DryRun && plan.Action == ActionInit {
		if err := writeInstallIntent(opts, plan); err != nil {
			return fmt.Errorf("failed to persist the unfinished install record: %w", err)
		}
	}

	runner := phase.NewRunner(opts.registry(), phase.NewFileStore(opts.Paths))
	summary, err := runner.Run(ctx, pc, phase.Options{
		Only:  plan.Phases,
		Scope: "install",
	})
	result.Summary = summary
	return err
}

// commitInstall 在 phase 全部成功后提交本机身份、desired 快照、配置缓存与
// postInstall 钩子，并在完整运行成功时清理安装记录。
func commitInstall(ctx context.Context, opts *Options, pc *phase.Context, plan *Plan) error {
	if opts.DryRun {
		return nil
	}
	// 登记本机身份与已应用基线：只有完整运行才提交。--only 没有应用整机配置，
	// 不能把 node.yaml 的 release/身份、desired 快照或 cluster.yaml 缓存写成
	// “新配置已应用”；否则下一次完整 repair 会漏掉跨 release 的二进制替换。
	if len(opts.Only) > 0 {
		opts.Report.Infof("partial run (--only): node.yaml, the desired snapshot, and the cluster.yaml cache will not be updated")
	} else {
		if err := saveNodeConfig(opts, plan); err != nil {
			return fmt.Errorf("failed to write local identity %s: %w", opts.Paths.NodeConfig(), err)
		}
		// 写出 desired 快照（/usr/local/kphase/desired）：之后的修复以它为基线。
		if err := writeDesired(opts, pc); err != nil {
			return fmt.Errorf("failed to write desired snapshot: %w", err)
		}
		// /usr/local/kphase/cluster.yaml 作为本机“已应用配置”的基线。
		// 首次同步没有这个文件时只能以 remote 为准；
		// 安装成功时把实际使用的配置写下来，后续 node repair 与 cert renew 可直接复用。
		if err := writeClusterConfig(opts.Paths.ClusterConfig(), pc.Cluster); err != nil {
			return fmt.Errorf("failed to write local config cache: %w", err)
		}
		// 只跑单个 phase 时不要重跑 postInstall 钩子：调用方要的是“只收敛
		// control-plane-vip/kubelet 等局部状态”，钩子里的业务动作不该被一次
		// 局部修复触发。
		if err := hostinit.RunHooks(ctx, pc.Cluster.Node.Hooks.PostInstall, opts.Report.Infof); err != nil {
			return fmt.Errorf("postInstall hook failed: %w", err)
		}
	}
	// 全部提交步骤（node.yaml、desired、cluster.yaml 缓存、postInstall）成功后才
	// 清除安装记录。崩溃在 node.yaml 写后、清理前时，记录仍在：原 init 命令
	// 仍可凭它续跑并复用 clusterID，完整的 node repair 成功后也会清掉它。
	if len(opts.Only) == 0 && (plan.Action == ActionInit || plan.Action == ActionSync) {
		if err := clearInstallIntentAfterCommit(opts, plan.Action); err != nil {
			return err
		}
	}
	return nil
}

// buildDesiredSpec 渲染本机 desired 状态。
// --diff 与写快照必须走同一条路径，否则两者看到的文件集合会漂移。
func buildDesiredSpec(pc *phase.Context) (*renderpkg.Spec, error) {
	return buildDesired(&renderpkg.Context{
		Cluster:       pc.Cluster,
		Host:          pc.Host,
		Node:          pc.Node,
		NodeNameValue: pc.NodeName(),
		BOM:           pc.BOM,
		Paths:         pc.Paths,
		Release:       pc.Release,
		ClusterID:     pc.ClusterID,
	})
}

// writeDesired 渲染节点的期望状态并把它固化为基线。
// 内容必须与 node repair 渲染的完全相同（render.DefaultBuilders），否则一次
// 修复就会把"快照里有、渲染里没有"的文件当成需要删除。网络层文件也在
// 快照里，因此这里必须传入 Node.spec.podCIDR。
//
// 注意：这里刻意不用 pc.RenderContext()——两者的映射并不等价：快照渲染
// 不能携带 IsInitNode 与 phase 渲染传入的 EtcdInitialCluster 覆盖（它们只代表
// 首次引导时的值，而快照的契约是"以已写入磁盘的现状为基线"）。但 NodeName 必须
// 带上实际值：首次 install 时 node.yaml 还没写入，若按 Host.Name 推导，hostname
// 策略的节点会在快照里留下 --hostname-override=<配置名>/--name=<配置名>，与磁盘上
// 的实际节点名不一致（status/--diff 会据此报 kubelet.service/etcd.service 漂移）。
func writeDesired(opts *Options, pc *phase.Context) error {
	spec, err := buildDesiredSpec(pc)
	if err != nil {
		return err
	}
	if err := renderpkg.NewStore(opts.Paths).Write(spec); err != nil {
		return err
	}
	opts.Report.Infof("wrote desired snapshot (%d files, %s)", len(spec.Files), spec.Hash())
	return nil
}

// writeClusterConfig 原子写入本机配置缓存。
func writeClusterConfig(path string, cfg *clusterconfig.Cluster) error {
	if cfg == nil {
		return nil
	}
	data, err := clusterconfig.MarshalCluster(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o600)
}

// hasRegularFiles 报告目录（递归）里是否存在非隐藏的普通文件。
// 读目录失败必须向上返回：把“无权限/IO 错误”当成“没有 etcd 数据”会绕过
// --force-init 保护。
func hasRegularFiles(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		found = true
		return fs.SkipAll
	})
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to inspect residual data directory %s: %w", dir, err)
	}
	return found, nil
}

// forcedPlan 为显式请求的动作构造计划。
func forcedPlan(opts *Options, plan *Plan, host *clusterconfig.Host, installedID string) (*Plan, error) {
	if len(opts.Only) > 0 && opts.ForceAction != ActionSync {
		return nil, fmt.Errorf("--only is only supported for kphase node repair on an installed node")
	}
	switch opts.ForceAction {
	case ActionInit:
		return forcedInitPlan(opts, plan, host, installedID)
	case ActionJoin:
		return forcedJoinPlan(opts, plan, host, installedID)
	case ActionSync:
		return forcedSyncPlan(opts, plan, host, installedID)
	default:
		return nil, fmt.Errorf("unknown forced action %q (valid: init, join, sync)", opts.ForceAction)
	}
}

// forcedInitPlan 为 kphase init 构造计划：优先续跑未完成的安装记录，
// 否则检查已安装节点/残留 etcd 数据的保护条件。
func forcedInitPlan(opts *Options, plan *Plan, host *clusterconfig.Host, installedID string) (*Plan, error) {
	if !host.IsMaster() {
		return nil, fmt.Errorf("init can only run on a master: local host %s has roles %s", host.Name, host.RolesString())
	}
	intent, err := loadInstallIntent(opts.Paths)
	if err != nil {
		return nil, err
	}
	if intent != nil {
		if err := resumeInstallIntent(opts, plan, installedID, intent); err != nil {
			return nil, err
		}
	} else {
		if installedID != "" && !opts.ForceInit {
			return nil, fmt.Errorf("this machine is already installed (node.yaml records clusterID=%s): init would mix the new state with the old identity/CA; "+
				"use kphase node repair for normal changes, reset --purge before rebuilding, or add --force-init for explicit disaster recovery", installedID)
		}
		// external etcd 下本机不运行本地 etcd；同名的 /var/lib/etcd 是
		// 无关残留，不能因为配置里有一个被忽略的 local.dataDir 就拒绝 init。
		if !opts.Cluster.ControlPlane.Etcd.IsExternal() {
			residual, err := hasRegularFiles(opts.Paths.EtcdData())
			if err != nil {
				return nil, err
			}
			if residual && !opts.ForceInit {
				return nil, fmt.Errorf("this machine has etcd data (%s); use --force-init when you really want to rebuild (disaster recovery only)", opts.Paths.EtcdData())
			}
		}
	}
	plan.Action = ActionInit
	plan.Reasons = append(plan.Reasons, "explicitly initialize the cluster with kphase init")
	if err := assignPhases(plan, ActionInit, host); err != nil {
		return nil, err
	}
	return plan, nil
}

// resumeInstallIntent 校验并复用未完成安装记录里的 clusterID。
func resumeInstallIntent(opts *Options, plan *Plan, installedID string, intent *installIntent) error {
	if err := intent.validate(opts, plan); err != nil {
		return fmt.Errorf("found an unfinished install record at %s (clusterID=%s) that does not match this init request: %v; "+
			"refusing to replace the original clusterID: restore the original identity/configuration and rerun, or remove that record only if you intend to abandon the unfinished cluster",
			installIntentPath(opts.Paths), intent.ClusterID, err)
	}
	if installedID != "" && installedID != intent.ClusterID && !opts.ForceInit {
		// 这个差异是 --force-init 的正常中间态：旧 node.yaml 要等全部
		// phase 成功提交后才被新 clusterID 覆盖。若 force-init 中途失败，
		// 重跑必须仍然显式带 --force-init 才能继续，不能悄悄越过已安装
		// 节点保护；一旦带上，就继续复用记录里的新 clusterID。
		return fmt.Errorf("local identity file %s records clusterID=%s, but unfinished install record %s records clusterID=%s; "+
			"this is expected after an interrupted --force-init: rerun with --force-init to continue clusterID=%s, "+
			"or restore the original identity", opts.Paths.NodeConfig(), installedID, installIntentPath(opts.Paths), intent.ClusterID, intent.ClusterID)
	}
	// 续跑必须复用原 clusterID；包括显式 --force-init 在内，都不能
	// 在这里悄悄生成新的 ID 覆盖尚未完成的集群身份。
	opts.ClusterID = intent.ClusterID
	plan.Reasons = append(plan.Reasons,
		fmt.Sprintf("resume the unfinished install recorded at %s and reuse clusterID=%s", installIntentPath(opts.Paths), intent.ClusterID))
	return nil
}

// forcedJoinPlan 为 kphase join 构造计划。
func forcedJoinPlan(opts *Options, plan *Plan, host *clusterconfig.Host, installedID string) (*Plan, error) {
	if installedID != "" {
		return nil, fmt.Errorf("this machine is already installed (node.yaml records clusterID=%s): join would overwrite the existing CA/identity; "+
			"use kphase node repair, or reset first and then join again", installedID)
	}
	if opts.JoinSecret == nil {
		return nil, fmt.Errorf("join requires --token; if this is the first master, use kphase init instead")
	}
	plan.Action = ActionJoin
	plan.Reasons = append(plan.Reasons, "explicitly join the cluster with kphase join (without waiting for cluster discovery)")
	if err := assignPhases(plan, ActionJoin, host); err != nil {
		return nil, err
	}
	return plan, nil
}

// forcedSyncPlan 为 kphase node repair 构造计划。
func forcedSyncPlan(opts *Options, plan *Plan, host *clusterconfig.Host, installedID string) (*Plan, error) {
	if installedID == "" {
		return nil, fmt.Errorf("this machine is not installed yet (missing %s); run kphase init or kphase join first", opts.Paths.NodeConfig())
	}
	installed, err := (&identity.Store{Dir: opts.Paths.Kphase()}).Load()
	if err != nil {
		return nil, err
	}
	if err := guardInstalledIdentity(opts, installed, plan); err != nil {
		return nil, err
	}
	if len(opts.Only) > 0 && opts.RebindIdentity {
		return nil, fmt.Errorf("--only cannot be combined with --rebind-identity: a partial run does not commit node identity/NodeName changes to node.yaml")
	}
	if err := checkReleaseMismatch(opts, installed); err != nil {
		return nil, err
	}
	if opts.ClusterID != "" && opts.ClusterID != installedID {
		return nil, fmt.Errorf("this machine has joined cluster %s, which does not match the expected %s: refusing to repair", installedID, opts.ClusterID)
	}
	plan.Action = ActionSync
	plan.Reasons = append(plan.Reasons, "idempotently repair the installed node via kphase node repair")
	if err := assignPhases(plan, ActionSync, host); err != nil {
		return nil, err
	}
	if len(opts.Only) > 0 {
		phases, err := selectPhases(plan.Phases, opts.Only)
		if err != nil {
			return nil, err
		}
		plan.Phases = phases
		plan.Reasons = append(plan.Reasons, "run only the phases selected by --only: "+strings.Join(phases, ", "))
	}
	return plan, nil
}

// checkReleaseMismatch 比较已安装物料与本次物料。物料相同（同一物料线的新
// 修订只修 kphase 自身，或同一站点物料用更新的 kphase 重打）时不拒绝、
// 不重启组件；物料变化默认拒绝，显式放行时把旧物料记到 PreviousRelease，
// 供 phase 判断需要重启组件。
func checkReleaseMismatch(opts *Options, installed *clusterconfig.NodeConfig) error {
	if installed == nil || opts.MaterialKey == "" {
		return nil
	}
	prev := installed.Material
	if prev == "" && installed.Release != "" {
		// 兼容旧 node.yaml：没有 material 字段时按旧 release 的物料线处理。
		if rel, err := bom.ParseRelease(installed.Release); err == nil {
			prev = rel.MaterialLine()
		}
	}
	if prev == "" || prev == opts.MaterialKey {
		return nil
	}
	if !opts.AllowReleaseMismatch {
		return fmt.Errorf("this machine was installed with material %s (kphase %s), but the current material is %s (kphase %s): repairing across materials may leave the node half-updated; "+
			"kphase does not support in-place material upgrades; add --allow-release-mismatch if you really want a one-time replacement of artifacts/binaries", prev, installed.Release, opts.MaterialKey, opts.Release)
	}
	// 显式放行后仍按"二进制变了"处理：phase 侧据此重启组件，
	// 否则修复只换了磁盘上的文件，旧进程会继续跑旧二进制。
	opts.PreviousRelease = prev
	return nil
}

// assignPhases 按动作填入该节点的 phase 列表。
func assignPhases(plan *Plan, action Action, host *clusterconfig.Host) error {
	phases, err := phasesFor(action, host)
	if err != nil {
		return err
	}
	plan.Phases = phases
	return nil
}

// guardInstalledIdentity 拒绝会让本机身份文件被静默改写的请求：--node 或解析出的
// NodeName 与 node.yaml 不一致（除非 --rebind-identity）。
func guardInstalledIdentity(opts *Options, installed *clusterconfig.NodeConfig, plan *Plan) error {
	if installed == nil {
		return nil
	}
	if opts.Node != "" && !opts.RebindIdentity {
		current := installed.HostName
		if current != "" && current != opts.Node {
			return fmt.Errorf("this machine is installed as node %q, but --node specifies %q: this would rewrite the local identity file; "+
				"add --rebind-identity if this is an intentional rename migration", current, opts.Node)
		}
	}
	if installed.NodeName != "" && installed.NodeName != plan.NodeName && !opts.RebindIdentity {
		return fmt.Errorf("this machine was installed with NodeName %q, which resolves to %q from the current config/hostname: "+
			"renaming a node leaves behind the old Node and old certificates; add --rebind-identity if this is an intentional rename migration", installed.NodeName, plan.NodeName)
	}
	return nil
}

// selectPhases 把调用方指定的 phase 收敛为本机计划内的子集，输出保持计划顺序。
// 顺序取计划而不是命令行：phase 之间有依赖（control-plane-vip 必须先于 kubelet），
// 让用户随意排列会得到一个看起来成功、实际错序的运行。
func selectPhases(planned, requested []string) ([]string, error) {
	allowed := make(map[string]bool, len(planned))
	for _, name := range planned {
		allowed[name] = true
	}
	want := make(map[string]bool, len(requested))
	for _, name := range requested {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !allowed[name] {
			return nil, fmt.Errorf("phase %q is not in this machine's repair plan (available here: %s)",
				name, strings.Join(planned, ", "))
		}
		want[name] = true
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("--only requires at least one phase name (available here: %s)", strings.Join(planned, ", "))
	}
	out := make([]string, 0, len(want))
	for _, name := range planned {
		if want[name] {
			out = append(out, name)
		}
	}
	return out, nil
}

// joinedPreparation 渲染加入准备的 dry-run 描述。
func joinedPreparation(plan Plan) string {
	if plan.IsMaster {
		return "decrypt the cluster certificate bundle with certificateKey (kube-system/kphase-certs; --certificate-key is required)"
	}
	return "fetch and verify the cluster CA from cluster-info (kubelet then completes TLS bootstrap)"
}

// phasesFor 返回某个动作的有序 phase 列表。
// 顺序即依赖：
//
//	主机 → 运行时 → 证书 → 凭据 → etcd → 控制面 → 集群初始化 →
//	控制面 VIP → kubelet → 标记 → 网络 → 附加组件
//
// 网络层在每个节点都要执行：CNI 配置由插件自己维护；kphase 的 network phase
// 只维护集群级对象，且这些对象只由 master 写入（worker 会跳过它们）。
// 单独列 phase；这里只列出"可能需要"的全集，
// Runner 会把不适用的标记为 skipped。
// phasePlanKey 是 phase 列表的选择条件：动作 + 节点角色。
type phasePlanKey struct {
	action Action
	master bool
	worker bool
}

// phaseBases 是按角色拆出的最小 phase 集合；动作差异只在于是否加 preflight、
// 是否包含 cluster-init。map 只负责把动作/角色映射到这些基础集合，避免同一份
// 列表抄四遍。
var (
	// controlPlanePhases 是纯控制面 master 的已安装/初始化集合。
	controlPlanePhases = []string{
		"host-init",
		"certs", "kubeconfig", "etcd", "etcd-health", "control-plane",
		"cluster-init", "control-plane-vip",
		"serving-csr",
		"network", "addon",
	}
	// controlPlaneJoinPhases 是加入已有集群的纯控制面 master：不重放 cluster-init。
	controlPlaneJoinPhases = []string{
		"host-init",
		"certs", "kubeconfig", "etcd", "etcd-health", "control-plane", "control-plane-vip",
		"serving-csr",
		"network", "addon",
	}
	// controlPlaneWorkerPhases 是 master+worker 混合节点。
	controlPlaneWorkerPhases = []string{
		"host-init", "runtime",
		"certs", "kubeconfig", "etcd", "etcd-health", "control-plane",
		"cluster-init", "control-plane-vip", "kubelet", "mark-control-plane",
		"network", "addon",
	}
	// controlPlaneWorkerJoinPhases 是加入已有集群的混合节点。
	controlPlaneWorkerJoinPhases = []string{
		"host-init", "runtime",
		"certs", "kubeconfig", "etcd", "etcd-health", "control-plane", "control-plane-vip",
		"kubelet", "mark-control-plane",
		"network", "addon",
	}
	// workerPhases 是纯 worker 的修复/升级集合。worker 通过 controlPlane.endpoint
	// （kube-vip VIP 或外部 LB/DNS）做 TLS Bootstrap，不需要 VIP phase。
	workerPhases = []string{
		"host-init", "runtime",
		"kubeconfig", "kubelet", "mark-control-plane",
		"network",
	}
)

// withPreflight 返回“首项加 preflight”的新切片；init/join 是首次安装，
// preflight 是闸门；sync 在已安装节点上不重跑端口占用检查。
func withPreflight(phases []string) []string {
	out := make([]string, 0, len(phases)+1)
	out = append(out, "preflight")
	return append(out, phases...)
}

// phasePlans 是所有动作/角色组合的唯一 phase “集合”表。
// 顺序不在这里表达：phasesFor 统一按 phase.CanonicalOrder 排序，避免展示顺序
// 与实际执行顺序出现两套真值。新增 phase 或调整角色规则只改 phaseBases。
var phasePlans = map[phasePlanKey][]string{
	{ActionInit, true, false}: withPreflight(controlPlanePhases),
	{ActionInit, true, true}:  withPreflight(controlPlaneWorkerPhases),
	{ActionJoin, true, false}: withPreflight(controlPlaneJoinPhases),
	{ActionJoin, true, true}:  withPreflight(controlPlaneWorkerJoinPhases),
	{ActionJoin, false, true}: withPreflight(workerPhases),
	{ActionSync, true, false}: controlPlanePhases,
	{ActionSync, true, true}:  controlPlaneWorkerPhases,
	{ActionSync, false, true}: workerPhases,
}

// phasesFor 返回动作/角色组合对应的有序 phase 列表。
// 角色组合由 config.Validate 保证（至少一个角色；init 还要求 master），
// 因此查表失败只会来自未校验的调用方，必须显式报错而不是静默跑空列表。
func phasesFor(action Action, host *clusterconfig.Host) ([]string, error) {
	master := host.IsMaster()
	worker := host.IsWorker()
	if phases, ok := phasePlans[phasePlanKey{action: action, master: master, worker: worker}]; ok {
		return phase.SortCanonical(phases), nil
	}
	return nil, fmt.Errorf("unsupported action/role combination: action=%s master=%t worker=%t", action, master, worker)
}

// missingPhases 报告哪些必需的 phase 尚未注册。
func missingPhases(reg *phase.Registry, required []string) []string {
	var out []string
	for _, name := range required {
		if !reg.Has(name) {
			out = append(out, name)
		}
	}
	return out
}

// saveNodeConfig 持久化本机节点身份。
func saveNodeConfig(opts *Options, plan *Plan) error {
	store := &identity.Store{Dir: opts.Paths.Kphase()}
	existing, err := store.Load()
	if err != nil {
		return err
	}
	if existing == nil {
		existing = &clusterconfig.NodeConfig{}
	}
	// clusterID 是集群身份：opts.ClusterID 为空时（例如 sync / 幂等修复的调用方
	// 没有传）**不能覆盖**已有值。真机实测：在已装好的节点上跑一次
	// 分步安装就把 node.yaml 的 clusterID 清空，之后所有
	// install 都被当成"没有安装记录"，只能 --force-init 恢复。
	if opts.ClusterID != "" {
		existing.ClusterID = opts.ClusterID
	}
	existing.HostName = plan.ConfigName
	existing.NodeName = plan.NodeName
	existing.Address = plan.Address
	existing.Roles = plan.Roles
	existing.Release = opts.Release
	existing.Material = opts.MaterialKey
	if existing.InstalledAt.IsZero() {
		existing.InstalledAt = opts.Now()
	}
	existing.UpdatedAt = opts.Now()
	return store.Save(existing)
}

// registry 返回实际生效的 phase 注册表。
func (o *Options) registry() *phase.Registry {
	if o.Registry != nil {
		return o.Registry
	}
	return phase.Default()
}

// defaults 填充未设置的选项。
func (o *Options) defaults() {
	if o.Cluster != nil {
		o.Paths = o.Cluster.WithDataDirs(o.Paths)
	}
	if o.BOM == nil {
		o.BOM = bom.MustLoad()
	}
	if o.Release == "" && o.BOM != nil {
		o.Release = o.BOM.Release
	}
	if o.MaterialKey == "" && o.BOM != nil {
		if key, err := material.KeyForNode(o.BOM); err == nil {
			o.MaterialKey = key
		}
	}
	if o.Report == nil {
		o.Report = output.Discard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Wait <= 0 {
		o.Wait = constants.DefaultInstallWait
	}
	if o.Resolver == nil {
		o.Resolver = &identity.Resolver{NodeConfigPath: o.Paths.NodeConfig()}
	}
}

// NewClusterID 生成集群身份。
// 用 128 位随机数而不是 UUID 库：无需引入依赖，且格式对运维人员友好。
func NewClusterID() (string, error) {
	id, err := randomHex(16)
	if err != nil {
		return "", fmt.Errorf("failed to generate clusterID: %w", err)
	}
	return "kp-" + id, nil
}

// randomHex 返回 n 个随机字节的十六进制编码。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
