package install

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// “init 已开始但尚未提交”的持久记录路径前缀由 constants.Paths 定位。
// 它和 node.yaml 的区别：node.yaml 只在全部 phase 与提交步骤成功后写入，
// intent 在 clusterID 生成后、第一个有副作用的 phase 之前写入。

// installIntent 是一次未完成 init 的续跑凭证。
//
// 只有与当前主机身份、配置摘要和 clusterID 全部匹配才允许续跑：clusterID 是
// 集群身份，重跑 init 不能静默生成新的 clusterID——那会让已经写入 etcd 的
// 数据、PKI 与 node 身份分属两个“集群”。摘要让“同一个节点、同一份配置”成为
// 可验证的前提；不要求向前兼容，结构变化直接拒绝旧记录。
type installIntent struct {
	// Version 是记录格式版本；目前唯一有效值为 1。
	Version int `json:"version"`
	// ClusterID 是首次 init 生成、之后不可变的集群身份。
	ClusterID string `json:"clusterID"`
	// HostName 是节点在 cluster.yaml 中的身份键（Host.Name）。
	HostName string `json:"hostName"`
	// NodeName 是实际的 Kubernetes NodeName。
	NodeName string `json:"nodeName"`
	// Address 是解析出的节点地址。
	Address string `json:"address"`
	// Roles 是节点的角色集合。
	Roles []clusterconfig.Role `json:"roles,omitempty"`
	// SharedConfigDigest / MasterConfigDigest 是产生该 intent 的配置摘要。
	// 前者约束所有共享字段，后者约束 master 的控制面/addons 字段。
	SharedConfigDigest string `json:"sharedConfigDigest"`
	MasterConfigDigest string `json:"masterConfigDigest"`
	// Release 只用于排障，不参与匹配：升级 kphase 后续跑一个失败安装是常见恢复路径。
	Release string `json:"release,omitempty"`
	// CreatedAt 是首次写入时间；续跑重写时保留。
	CreatedAt time.Time `json:"createdAt,omitzero"`
}

// installIntentPath 返回未完成安装记录路径。
func installIntentPath(paths constants.Paths) string {
	return paths.InstallIntent()
}

// PendingInit 报告磁盘上是否存在未完成的 init 记录。它只做存在性检查，是否
// 允许续跑由 Decide 匹配身份/配置后决定；kphase init 用它避免“已有 apiserver
// 在监听”的前置检查挡住一次本来就该续跑的 install（失败的 init 可能已经
// 启动了 apiserver）。记录损坏或与配置不匹配时 Decide 仍会明确拒绝。
func PendingInit(paths constants.Paths) bool {
	_, err := os.Stat(installIntentPath(paths))
	return err == nil
}

// loadInstallIntent 读取未完成安装记录；不存在时返回 (nil, nil)。
// 记录损坏必须报错而不是忽略：静默忘掉它会让下一次 init 生成新的 clusterID，
// 正是本记录要防止的情况。
func loadInstallIntent(paths constants.Paths) (*installIntent, error) {
	path := installIntentPath(paths)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read unfinished install record %s: %w", path, err)
	}
	intent := &installIntent{}
	if err := jsonx.UnmarshalStrict(data, intent); err != nil {
		return nil, fmt.Errorf("unfinished install record %s is corrupt: %w (remove it only if you intend to abandon that cluster)", path, err)
	}
	if intent.Version != 1 {
		return nil, fmt.Errorf("unfinished install record %s has unsupported version %d", path, intent.Version)
	}
	if strings.TrimSpace(intent.ClusterID) == "" ||
		strings.TrimSpace(intent.HostName) == "" ||
		strings.TrimSpace(intent.NodeName) == "" ||
		strings.TrimSpace(intent.SharedConfigDigest) == "" ||
		strings.TrimSpace(intent.MasterConfigDigest) == "" {
		return nil, fmt.Errorf("unfinished install record %s is incomplete; refusing to guess the original cluster identity", path)
	}
	return intent, nil
}

// newInstallIntent 根据当前选项与计划构造记录。
func newInstallIntent(opts *Options, plan *Plan) (*installIntent, error) {
	if strings.TrimSpace(opts.ClusterID) == "" {
		return nil, fmt.Errorf("cannot record an unfinished install without a clusterID")
	}
	shared, err := clusterconfig.SharedConfigDigest(opts.Cluster)
	if err != nil {
		return nil, fmt.Errorf("failed to compute shared config digest for the unfinished install record: %w", err)
	}
	master, err := clusterconfig.MasterConfigDigest(opts.Cluster)
	if err != nil {
		return nil, fmt.Errorf("failed to compute master config digest for the unfinished install record: %w", err)
	}
	return &installIntent{
		Version:            1,
		ClusterID:          opts.ClusterID,
		HostName:           plan.ConfigName,
		NodeName:           plan.NodeName,
		Address:            plan.Address,
		Roles:              sortedRoles(plan.Roles),
		SharedConfigDigest: shared,
		MasterConfigDigest: master,
		Release:            opts.Release,
		CreatedAt:          opts.Now(),
	}, nil
}

// sortedRoles 返回排序后的角色副本，避免 Host.Roles 的顺序差异造成误判。
func sortedRoles(in []clusterconfig.Role) []clusterconfig.Role {
	out := append([]clusterconfig.Role(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// validate 校验记录是否描述“这一次 init 的同一台主机、同一份配置”。
// opts.ClusterID 为空表示调用方尚未指定 clusterID（将由记录续用）；非空时必须一致。
func (in *installIntent) validate(opts *Options, plan *Plan) error {
	if opts.ClusterID != "" && opts.ClusterID != in.ClusterID {
		return fmt.Errorf("the unfinished install recorded clusterID=%s, but this run uses clusterID=%s", in.ClusterID, opts.ClusterID)
	}
	if in.HostName != plan.ConfigName || in.NodeName != plan.NodeName {
		return fmt.Errorf("local identity differs from the unfinished install (recorded hostName=%s nodeName=%s, current hostName=%s nodeName=%s)",
			in.HostName, in.NodeName, plan.ConfigName, plan.NodeName)
	}
	if in.Address != plan.Address {
		return fmt.Errorf("node address differs from the unfinished install (recorded %s, current %s)", in.Address, plan.Address)
	}
	if !slices.Equal(sortedRoles(in.Roles), sortedRoles(plan.Roles)) {
		return fmt.Errorf("node roles differ from the unfinished install (recorded %v, current %v)", sortedRoles(in.Roles), sortedRoles(plan.Roles))
	}
	shared, err := clusterconfig.SharedConfigDigest(opts.Cluster)
	if err != nil {
		return fmt.Errorf("failed to compute shared config digest: %w", err)
	}
	if in.SharedConfigDigest != shared {
		return fmt.Errorf("shared cluster configuration changed since the install started (recorded digest %s, current %s)", in.SharedConfigDigest, shared)
	}
	master, err := clusterconfig.MasterConfigDigest(opts.Cluster)
	if err != nil {
		return fmt.Errorf("failed to compute master config digest: %w", err)
	}
	if in.MasterConfigDigest != master {
		return fmt.Errorf("master configuration changed since the install started (recorded digest %s, current %s)", in.MasterConfigDigest, master)
	}
	return nil
}

// writeInstallIntent 原子写入（或刷新）未完成安装记录。
// 已存在但不匹配的记录必须拒绝覆盖：覆盖它等同于悄悄换掉未完成安装的 clusterID。
func writeInstallIntent(opts *Options, plan *Plan) error {
	path := installIntentPath(opts.Paths)
	intent, err := newInstallIntent(opts, plan)
	if err != nil {
		return err
	}
	existing, err := loadInstallIntent(opts.Paths)
	if err != nil {
		return err
	}
	if existing != nil {
		if err := existing.validate(opts, plan); err != nil {
			return fmt.Errorf("refusing to replace unfinished install record %s (clusterID=%s): %w", path, existing.ClusterID, err)
		}
		intent.CreatedAt = existing.CreatedAt
	}
	data, err := jsonx.MarshalIndent(intent)
	if err != nil {
		return fmt.Errorf("failed to encode unfinished install record: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("failed to write unfinished install record %s: %w", path, err)
	}
	return nil
}

// clearInstallIntent 删除未完成安装记录；记录不存在时是幂等的。
func clearInstallIntent(paths constants.Paths) error {
	path := installIntentPath(paths)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to clear unfinished install record %s: %w", path, err)
	}
	return nil
}

// clearInstallIntentAfterCommit 在整机提交完成后清理记录。
// 只清除与本次提交 clusterID 相同的记录：属于另一个未完成集群的记录不能被
// 一次无关的成功 repair 顺手删掉。出现损坏记录时，init 必须报错；repair 已经
// 成功，只告警并保留现场供排查。
func clearInstallIntentAfterCommit(opts *Options, action Action) error {
	intent, err := loadInstallIntent(opts.Paths)
	if err != nil {
		if action == ActionInit {
			return err
		}
		opts.Report.Warnf("failed to inspect the unfinished install record after a successful repair: %v", err)
		return nil
	}
	if intent == nil {
		return nil
	}
	if intent.ClusterID != opts.ClusterID {
		opts.Report.Debugf("leaving unfinished install record %s for clusterID=%s: this node committed clusterID=%s",
			installIntentPath(opts.Paths), intent.ClusterID, opts.ClusterID)
		return nil
	}
	if err := clearInstallIntent(opts.Paths); err != nil {
		if action == ActionInit {
			return err
		}
		opts.Report.Warnf("%v", err)
	}
	return nil
}
