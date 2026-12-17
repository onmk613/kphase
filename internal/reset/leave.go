package reset

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/util/output"
)

// ErrNoClient 表示缺少集群客户端（没有 admin 凭据）。
var ErrNoClient = errors.New("缺少集群客户端：需要 master 上的 admin kubeconfig")

// LeaveResetFunc 执行本机重置（leave 的最后一步，见 doc.go 的步骤说明）。
// 注入它有两个目的：调用方可以不真的清理主机；CLI 可以带上 --keep-data 等开关。
type LeaveResetFunc func(ctx context.Context, opts *LeaveOptions) error

// LeaveOptions 是 Leave 的全部依赖与开关。
type LeaveOptions struct {
	// Paths 解析路径（node.yaml、reset 的目标）。
	Paths constants.Paths
	// Client 是集群侧凭据（master 上的 admin kubeconfig）；必需。
	Client kubernetes.Interface
	// NodeName 是目标节点的实际 Kubernetes/etcd 节点名（nodeName 策略的结果）。
	// 留空时 Leave 从 node.yaml 读取。
	NodeName string
	// Force 跳过 cordon 失败与 etcd 法定人数校验（节点已损坏时使用）。
	Force bool
	// RemoveEtcdMember 表示目标节点是 etcd 成员，需要移除。
	RemoveEtcdMember bool
	// KeepData / KeepHostInit 原样传给本机 reset（CLI 开关）。
	KeepData     bool
	KeepHostInit bool
	// Purge 原样传给本机 reset（CLI：--purge）。
	Purge bool
	// ContainerdDataDir 是 --purge 时要删除的 containerd 数据目录。
	ContainerdDataDir string
	// CNIPlugin 原样传给本机 reset；只清理该 plugin 下属 kphase 自管的 CNI 文件。
	CNIPlugin string
	// Report 接收进度消息。
	Report output.Reporter
	// DryRun 只输出计划，不改集群与主机。
	DryRun bool

	// StopKubelet 在删除 Node 之前停掉本机 kubelet，避免
	// kubelet 在 Node 删除后立即重新注册。nil 时跳过（特殊环境）。
	StopKubelet func(ctx context.Context) error
	// Etcd 管理 etcd 成员；RemoveEtcdMember 为 true 时必需。
	Etcd EtcdMembers
	// Reset 执行本机重置；nil 时调用 internal/reset。
	Reset LeaveResetFunc
}

// LeaveResult 是 Leave 的执行结果。
type LeaveResult struct {
	// NodeName 是目标节点名。
	NodeName string `json:"nodeName"`
	// EtcdMemberRemoved 表示 etcd 成员已被移除。
	EtcdMemberRemoved bool `json:"etcdMemberRemoved,omitzero"`
	// EtcdMemberID 是被移除的成员 ID。
	EtcdMemberID uint64 `json:"etcdMemberID,omitzero"`
	// NodeDeleted 表示 Node 对象已删除。
	NodeDeleted bool `json:"nodeDeleted,omitzero"`
	// Reset 表示本机 reset 已执行（仅 Leave）。
	Reset bool `json:"reset,omitzero"`
	// Skipped 列出被跳过的动作及原因。
	Skipped []string `json:"skipped,omitempty"`
	// Warnings 是需要人工留意的提示。
	Warnings []string `json:"warnings,omitempty"`
}

// Leave 让本节点退出集群。
// 顺序与 doc.go 一致：cordon → etcd 成员前置检查（法定人数）→ 停 kubelet
// → 删除 Node 对象 → 提示从 cluster.yaml 删除节点条目 → etcd 成员移除 → 本机 reset。
// etcd 的只读检查放在停 kubelet 之前：法定人数不足时在这里失败，节点仍留在集群里
// 正常工作；停了 kubelet 再失败会让一个"半退出"的节点留在集群里。
func Leave(ctx context.Context, opts *LeaveOptions) (*LeaveResult, error) {
	o, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	res := &LeaveResult{NodeName: o.NodeName}

	// cordon；驱逐由运维在执行前用 kubectl drain 完成。
	if o.DryRun {
		o.Report.Infof("将把节点 %s 标记为不可调度（dry-run）", o.NodeName)
	} else if err := cordonNode(ctx, o.Client, o.NodeName); err != nil {
		if !o.Force {
			return res, fmt.Errorf("cordon 节点 %s 失败（--force-leave 可跳过）：%w", o.NodeName, err)
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf("cordon 失败（--force-leave 继续）：%v", err))
		o.Report.Warnf("cordon 失败（--force-leave 继续）：%v", err)
	} else {
		o.Report.Infof("已把节点 %s 标记为不可调度", o.NodeName)
		warnPodsOnNode(ctx, o, o.NodeName)
	}

	// etcd 成员前置检查（成员存在性、法定人数）：只读，失败时什么都没改。
	var member *etcd.Member
	if o.RemoveEtcdMember && !o.DryRun {
		member, err = checkEtcdRemovable(ctx, o, res)
		if err != nil {
			return res, err
		}
	}

	// 先停 kubelet，避免删除 Node 后 kubelet 立刻重新注册；随后
	// removeFromCluster 依次删除 Node、写配置、移除 etcd 成员。
	if !o.DryRun && o.StopKubelet != nil {
		if err := o.StopKubelet(ctx); err != nil {
			return res, fmt.Errorf("停止 kubelet 失败，已中止退群: %w", err)
		}
		o.Report.Infof("已停止 kubelet（避免 Node 重新注册）")
	}

	// Node 对象 → 配置提示 → etcd 成员移除（member 已在前置检查里算好）。
	if err := removeFromCluster(ctx, o, res, member); err != nil {
		return res, err
	}

	// 最后一步：本机 reset。
	if err := o.Reset(ctx, o); err != nil {
		return res, err
	}
	res.Reset = true
	return res, nil
}

// removeFromCluster 执行集群侧清理：Node 对象 → 配置提示 → etcd 成员。
//
// 顺序是刻意的：先删 Node，最后移除 etcd 成员。移除成员后 apiserver 可能
// 立即失去存储，因此它是最后一步；所有步骤都对 NotFound/已移除幂等。
// member 是 checkEtcdRemovable 算好的目标成员；nil 表示不需要（或已跳过）移除。
func removeFromCluster(ctx context.Context, o *LeaveOptions, res *LeaveResult, member *etcd.Member) error {
	// Node 对象。
	if o.DryRun {
		o.Report.Infof("将删除 Node 对象 %s（dry-run）", o.NodeName)
	} else if err := deleteNodeObject(ctx, o.Client, o.NodeName); err != nil {
		return err
	} else {
		res.NodeDeleted = true
		o.Report.Infof("已删除 Node 对象 %s", o.NodeName)
	}

	// 提示运维从 cluster.yaml 删除节点条目：配置不是集群内副本，
	// cordon/Node/etcd 仍是 leave 的职责，文件编辑留给持有配置文件的人。
	res.Skipped = append(res.Skipped,
		fmt.Sprintf("集群配置是本地文件：请从 cluster.yaml 删除主机 %s 的条目", o.NodeName))
	o.Report.Infof("请从 cluster.yaml 删除主机 %s 的条目；kphase 不维护集群内配置副本", o.NodeName)

	// etcd 成员移除；member 为 nil 表示成员不存在、单成员 --force 跳过或 dry-run。
	if o.RemoveEtcdMember {
		if member == nil {
			return nil
		}
		if err := o.Etcd.Remove(ctx, member.ID); err != nil {
			return err
		}
		res.EtcdMemberRemoved = true
		res.EtcdMemberID = member.ID
		o.Report.Infof("已移除 etcd 成员 %s（ID=%d）", member.Name, member.ID)
	} else {
		res.Skipped = append(res.Skipped, "本节点不是 etcd 成员，跳过 etcd 成员移除")
	}
	return nil
}

// checkEtcdRemovable 是成员移除的只读前置检查：定位成员、处理单成员 --force 跳过、
// 校验法定人数。返回要移除的成员；nil 表示无需移除（成员不存在或已跳过）。
// 它不改动集群，因此可以在停 kubelet 之前安全执行。
func checkEtcdRemovable(ctx context.Context, o *LeaveOptions, res *LeaveResult) (*etcd.Member, error) {
	if o.Etcd == nil {
		return nil, errors.New("需要 etcd 成员客户端才能移除 etcd 成员：请确认本机是 etcd 成员且 PKI 可用")
	}
	members, err := o.Etcd.List(ctx)
	if err != nil {
		return nil, err
	}
	// 复用 internal/etcd 的匹配语义（先名字、再 peer URL 集合）。
	// 这里只按节点名查找：kphase 用节点名作 etcd --name。不做子串地址匹配
	// （本机 10.0.0.1 会误匹配另一台 10.0.0.11）；生产路径不传地址，名字匹配足够。
	member, found, err := etcd.FindMember(members, o.NodeName, nil)
	if err != nil {
		return nil, err
	}
	if !found {
		res.Skipped = append(res.Skipped, fmt.Sprintf("etcd 成员列表中没有 %s，跳过", o.NodeName))
		o.Report.Infof("etcd 成员列表中没有 %s，跳过成员移除", o.NodeName)
		return nil, nil
	}
	// 只剩一个投票成员时无法再移除它（etcd 会拒绝 "not enough started
	// members"）：--force 不能绕过“最后一个 voter”保护。注意必须按 voter
	// 数判断，不能按成员总数：1 voter + N learner 的 len(members) 仍大于 1。
	// --force-leave 下跳过成员删除并继续清理本机。
	voters := 0
	for _, m := range members {
		if !m.IsLearner {
			voters++
		}
	}
	if o.Force && voters <= 1 {
		res.Skipped = append(res.Skipped, fmt.Sprintf("etcd 只有 %d 个投票成员，--force-leave 跳过成员移除", voters))
		o.Report.Warnf("etcd 只有 %d 个投票成员，--force-leave 跳过成员移除，继续清理本机", voters)
		return nil, nil
	}
	if !o.Force {
		if err := o.Etcd.CanRemove(ctx, member.ID); err != nil {
			return nil, err
		}
	}
	return &member, nil
}

// withDefaults 校验必需项并补齐默认值。
// 集群凭据在最前面校验：leave 是集群级操作，
// 没有 admin kubeconfig 就必须在改动任何东西之前失败。
func (o *LeaveOptions) withDefaults() (*LeaveOptions, error) {
	if o == nil {
		return nil, errors.New("leave: LeaveOptions 为空")
	}
	if o.Client == nil {
		return nil, ErrNoClient
	}
	cp := *o
	if cp.NodeName == "" {
		name, err := localNodeName(cp.Paths)
		if err != nil {
			return nil, err
		}
		cp.NodeName = name
	}
	if cp.Report == nil {
		cp.Report = output.Discard()
	}
	if cp.Reset == nil {
		cp.Reset = defaultReset
	}
	return &cp, nil
}

// localNodeName 从本机身份文件读取节点名。
func localNodeName(paths constants.Paths) (string, error) {
	node, err := identity.NewStore(paths.Kphase()).Load()
	if err != nil {
		return "", fmt.Errorf("读取本机身份 %s 失败: %w", paths.NodeConfig(), err)
	}
	if node == nil || node.NodeName == "" {
		return "", fmt.Errorf("无法确定本机节点名：%s 不存在或不含 nodeName；请显式指定节点名", paths.NodeConfig())
	}
	return node.NodeName, nil
}

// resetOptions 把 LeaveOptions 里镜像自 reset.Options 的开关映射成 reset.Options。
// 映射只在这里出现一次：defaultReset 与需要拿到同一份参数的 CLI 调用方共用。
// LeaveOptions 保持平铺的公开字段（cli/reset 以字面量构造），因此不嵌入 reset.Options。
func (o *LeaveOptions) resetOptions() *Options {
	return &Options{
		Paths:             o.Paths,
		KeepData:          o.KeepData,
		KeepHostInit:      o.KeepHostInit,
		Purge:             o.Purge,
		ContainerdDataDir: o.ContainerdDataDir,
		CNIPlugin:         o.CNIPlugin,
		DryRun:            o.DryRun,
		Report:            o.Report,
	}
}

// defaultReset 用 internal/reset 执行本机重置。
func defaultReset(ctx context.Context, o *LeaveOptions) error {
	_, err := Run(ctx, o.resetOptions())
	return err
}
