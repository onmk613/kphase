package etcdbackup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// 恢复流程的默认等待参数。etcd 首次打开恢复出的 db 要建 WAL/索引，比普通重启慢；
// 多成员集群在本机恢复后要等其余成员才有 quorum，所以只做短等待并提示。
const (
	// DefaultEtcdHealthTimeout 是等待本机 etcd /health 的上限（单成员）。
	DefaultEtcdHealthTimeout = 5 * time.Minute
	// DefaultAPIServerTimeout 是等待 kube-apiserver /readyz 的上限。
	DefaultAPIServerTimeout = 90 * time.Second
	// MultiMemberHealthTimeout 是多成员集群里等待 /health 与 /readyz 的上限：
	// 本机恢复后其余成员尚未恢复时没有 quorum，等太久没有意义，只提示。
	MultiMemberHealthTimeout = 15 * time.Second
	// DefaultRestorePollInterval 是两次探测之间的间隔。
	DefaultRestorePollInterval = 2 * time.Second
	// EtcdDirMode 是 etcd 数据目录的权限（etcd 要求 0700）。
	EtcdDirMode = 0o700
)

// RestoreOptions 是 restore 的全部依赖。
type RestoreOptions struct {
	// File 是快照路径。
	File string
	// Local 是已解析的本机身份（必须是堆叠 etcd 的 master）。
	Local *Local
	// Force 跳过 clusterID 校验与多成员拒绝。
	Force bool
	// ClusterQuiesced 表示操作者已确认全部 master 的 kube-apiserver 都已停止。
	// 多成员 restore 的代码只能停本机 apiserver，无法锁住其它成员继续接收
	// 写入；没有这个显式确认就必须拒绝，不能把“其余成员还在写”的数据丢失
	// 包装成顺序恢复流程。
	ClusterQuiesced bool
	// DryRun 只打印步骤。
	DryRun bool
	// APIServerPort 是 kube-apiserver 的 HTTPS 端口（cluster.APIServerPort()）。
	APIServerPort int
	// Utl 执行 etcdutl；Path 为空时按 BinDir 解析。
	Utl EtcdUtl
	// BinDir 是物料安装目录（/usr/local/bin）。
	BinDir string
	// Store 读取快照与 meta；nil 用 OSStore。
	Store Store
	// FS 改名数据目录；nil 用 OSFileSystem。
	FS FileSystem
	// Services 执行 systemctl；nil 用 systemd.DefaultManager()。
	Services ServiceManager
	// Health 探测 etcd /health 与 apiserver /readyz；nil 用 controlplane.NewHTTPChecker()。
	Health controlplane.HealthChecker
	// EtcdHealthTimeout / APIServerTimeout / PollInterval / Sleep 控制等待；零值取默认。
	EtcdHealthTimeout time.Duration
	APIServerTimeout  time.Duration
	PollInterval      time.Duration
	Sleep             func(time.Duration)
	// Report 接收进度。
	Report output.Reporter
	// Now 返回当前时间（备份目录时间戳）；nil 用 time.Now。
	Now func() time.Time
}

// RestoreResult 是 restore 的输出；table 与 json/yaml 共用。
type RestoreResult struct {
	// File 是快照路径。
	File string `json:"file"`
	// NodeName / ClusterID 是本机身份。
	NodeName  string `json:"nodeName"`
	ClusterID string `json:"clusterID"`
	// ClusterIDMatched 表示快照 meta 的 clusterID 与本机一致。
	ClusterIDMatched bool `json:"clusterIDMatched"`
	// DataDir 是本机 etcd 数据目录。
	DataDir string `json:"dataDir"`
	// PreviousDataDir 是改名保留的恢复前数据目录（回退用）。
	PreviousDataDir string `json:"previousDataDir,omitempty"`
	// FailedDataDir 是回滚时被移开的恢复目录（排查用）。
	FailedDataDir string `json:"failedDataDir,omitempty"`
	// RolledBack 表示失败后已把旧数据目录放回。
	RolledBack bool `json:"rolledBack,omitzero"`
	// Restored 表示恢复流程全部完成。
	Restored bool `json:"restored"`
	// Revision 是恢复到集群的 revision。
	Revision int64 `json:"revision"`
	// MemberCount 是配置里的堆叠 etcd 成员数。
	MemberCount int `json:"memberCount"`
	// Force / DryRun 原样回显。
	Force  bool `json:"force"`
	DryRun bool `json:"dryRun"`
	// Warnings 是需要人工留意的提示。
	Warnings []string `json:"warnings,omitempty"`
	// Notes 是多成员恢复等逐步指引。
	Notes []string `json:"notes,omitempty"`
	// Plan 是 dry-run 将执行的步骤（--output json 时可机器读取）。
	Plan []string `json:"plan,omitempty"`
}

// restoreState 记录一次恢复“改了什么”，供失败路径回滚与兜底重启使用。
type restoreState struct {
	// apiStopped 为 true 表示是本命令停掉了 apiserver，必须由本命令拉回来。
	apiStopped bool
	// etcdWasActive 表示执行前 etcd 在运行（回滚后要重新启动）。
	etcdWasActive bool
	// oldDir 是改名后的旧数据目录；空表示执行前没有数据目录。
	oldDir string
}

// Restore 用快照恢复本机堆叠 etcd。
//
// 前置闸门（任何一项不过都不动本机）：快照校验通过；meta 的 clusterID 等于本机
// node.yaml（--force 跳过）；多成员集群显式 --force。
// 步骤见 run；每一步都打印，失败即停，并在 etcd 未健康前自动回滚旧数据目录。
func Restore(ctx context.Context, opts *RestoreOptions) (*RestoreResult, error) {
	o, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	res := &RestoreResult{
		File:        o.File,
		NodeName:    o.Local.NodeName,
		ClusterID:   o.Local.ClusterID,
		DataDir:     o.Local.DataDir,
		MemberCount: o.Local.MemberCount,
		Force:       o.Force,
		DryRun:      o.DryRun,
	}

	// 闸门 1：快照必须先通过校验（bolt 完整性、meta 一致性）。
	vr, err := Verify(ctx, &VerifyOptions{File: o.File, Utl: o.Utl, Store: o.Store, Report: o.Report})
	if err != nil {
		return res, fmt.Errorf("快照校验未通过，拒绝恢复：%w", err)
	}
	res.Revision = vr.Revision

	// 闸门 2：clusterID。没有 meta 的快照无法证明来源，同样要求 --force。
	switch {
	case vr.Meta == nil:
		if !o.Force {
			return res, errors.New("拒绝恢复：快照没有 .meta.json，无法确认它来自本集群；确认无误后加 --force")
		}
		res.Warnings = append(res.Warnings, "快照没有 .meta.json，已因 --force 跳过 clusterID 校验")
	case vr.Meta.ClusterID == "" || vr.Meta.ClusterID != o.Local.ClusterID:
		if !o.Force {
			return res, fmt.Errorf("拒绝恢复：快照来自集群 %q，本机集群 ID 为 %q；别的集群的快照带着不同的 PKI，恢复后所有对象都对不上证书。确认要强制恢复请加 --force",
				displayID(vr.Meta.ClusterID), o.Local.ClusterID)
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf("快照 clusterID %q 与本机 %q 不一致，已因 --force 继续", vr.Meta.ClusterID, o.Local.ClusterID))
	default:
		res.ClusterIDMatched = true
	}

	// 闸门 3：多成员。恢复期间集群不可用，且每个成员必须用同一份快照依次恢复。
	if o.Local.MemberCount > 1 {
		if !o.Force {
			return res, fmt.Errorf("拒绝恢复：集群配置了 %d 个堆叠 etcd 成员（%s）。多成员恢复期间集群不可用，且每个成员必须用同一份快照依次恢复（cluster ID 才一致）；确认已理解后加 --force",
				o.Local.MemberCount, strings.Join(o.Local.Provider.ConfiguredNames(), ", "))
		}
		if !o.ClusterQuiesced {
			msg := "拒绝恢复：多成员 etcd 恢复前必须先在全部 master 停止 kube-apiserver（本命令只停本机），" +
				"确认其它 apiserver 不再接收写入后加 --cluster-quiesced 重新执行；否则后续成员恢复会用旧快照覆盖已提交的数据"
			if !o.DryRun {
				return res, errors.New(msg)
			}
			res.Warnings = append(res.Warnings, "dry-run："+msg+"（真实执行需要 --cluster-quiesced）")
		}
		res.Notes = multiMemberNotes(o, vr)
		for _, n := range res.Notes {
			o.Report.Warnf("%s", n)
		}
	}

	if o.DryRun {
		res.Plan = o.plan(res)
		o.Report.Infof("dry-run：将在 %s 上执行以下步骤（不会改动本机）", o.Local.NodeName)
		for _, s := range res.Plan {
			o.Report.Infof("  - %s", s)
		}
		return res, nil
	}
	if err := o.run(ctx, res); err != nil {
		return res, err
	}
	return res, nil
}

// run 执行恢复；步骤编号与 docs/etcd-backup.md 一致。
func (o *RestoreOptions) run(ctx context.Context, res *RestoreResult) error {
	st := &restoreState{}
	// 兜底：任何返回路径（包括 etcdutl/systemctl 失败）都要把本命令停掉的 apiserver
	// 拉回来。控制面在 kphase 里是 systemd unit 而不是静态 Pod，所以不存在
	// “把 manifest 移回”的问题，等价动作就是重新 start unit。
	defer func() {
		if o.Local.MemberCount > 1 {
			// 多成员恢复必须保持所有 apiserver 停止，直到全部成员都用同一份
			// 快照恢复完。中途重启会让已恢复的 etcd 重新形成 quorum 并接收
			// 写入，随后又被下一个成员的旧快照覆盖。由运维在全部完成后启动。
			if st.apiStopped {
				o.Report.Warnf("多成员恢复：保持本机 kube-apiserver 停止；所有成员恢复完成后再逐台 systemctl start kube-apiserver")
			}
			return
		}
		cleanupCtx, cancel := o.cleanupContext(ctx)
		defer cancel()
		o.ensureAPIServer(cleanupCtx, st)
	}()

	apiUnit := constants.ComponentAPIServer + ".service"
	etcdUnit := o.Local.ServiceName
	ts := fsutil.Timestamp(o.Now())

	// 1. 停 apiserver：恢复期间不能有任何客户端往 etcd 写入。
	step := o.Report.Step("停止 kube-apiserver")
	active, err := o.Services.IsActive(ctx, apiUnit)
	if err != nil {
		step(err)
		return err
	}
	// 无条件 stop：is-active 对 crash-loop 的 unit 也返回 false，但进程可能正在
	// 重启窗口里；stop 对已停止的 unit 是 no-op，统一执行最安全。
	if err := o.Services.Action(ctx, apiUnit, "stop"); err != nil {
		step(err)
		return err
	}
	st.apiStopped = active
	if !active {
		o.Report.Debugf("%s 执行前未运行，恢复后不会自动启动", apiUnit)
	}
	step(nil)

	// 2. 停 etcd。
	step = o.Report.Step("停止 etcd")
	etcdActive, err := o.Services.IsActive(ctx, etcdUnit)
	if err != nil {
		step(err)
		return err
	}
	st.etcdWasActive = etcdActive
	if err := o.Services.Action(ctx, etcdUnit, "stop"); err != nil {
		step(err)
		return fmt.Errorf("%w；apiserver 会在返回前重新启动，确认 systemd 可用后重新执行", err)
	}
	step(nil)

	// 3. 旧数据目录改名保留：不删除，回退只差一次 rename。
	step = o.Report.Step("保留旧数据目录")
	backup := o.Local.DataDir + ".pre-restore-" + ts
	if _, err := o.FS.Stat(o.Local.DataDir); err == nil {
		if err := o.FS.Rename(o.Local.DataDir, backup); err != nil {
			step(err)
			return err
		}
		st.oldDir = backup
		res.PreviousDataDir = backup
		o.Report.Debugf("旧数据目录已改名为 %s", backup)
	} else {
		o.Report.Warnf("数据目录 %s 不存在：将直接恢复到该路径", o.Local.DataDir)
	}
	step(nil)

	// 4. etcdutl snapshot restore。
	step = o.Report.Step("etcdutl snapshot restore")
	args := RestoreArgs{
		File:           o.File,
		DataDir:        o.Local.DataDir,
		Name:           o.Local.NodeName,
		InitialCluster: o.Local.InitialClusterString(),
		PeerURLs:       o.Local.PeerURL,
	}
	if err := o.Utl.Restore(ctx, args); err != nil {
		step(err)
		return o.failWithRollback(ctx, st, res, ts, backup, err)
	}
	// etcdutl 以 root 运行，属主已是 root；权限显式收敛到 0700（etcd 的要求）。
	if err := o.FS.Chmod(o.Local.DataDir, EtcdDirMode); err != nil {
		o.Report.Warnf("设置 %s 权限为 0700 失败（继续）：%v", o.Local.DataDir, err)
	}
	step(nil)

	// 5. 启动 etcd 并等待 /health。
	step = o.Report.Step("启动 etcd 并等待健康")
	if err := o.Services.Action(ctx, etcdUnit, "start"); err != nil {
		step(err)
		return o.failWithRollback(ctx, st, res, ts, backup, err)
	}
	if err := o.waitEtcd(ctx); err != nil {
		if o.Local.MemberCount > 1 {
			// 多成员：本机恢复后其余成员还没恢复就没有 quorum，等不到健康是预期；
			// 数据本身已校验通过，不回滚。
			res.Warnings = append(res.Warnings, fmt.Sprintf("本机 etcd 已启动，但 %s 内未健康：多成员集群需要其余成员用同一份快照恢复并启动后才有 quorum（%v）", MultiMemberHealthTimeout, err))
			o.Report.Warnf("%s", res.Warnings[len(res.Warnings)-1])
		} else {
			step(err)
			return o.failWithRollback(ctx, st, res, ts, backup, err)
		}
	}
	step(nil)

	// 6. 启动 apiserver 并等待 /readyz。此时不再回滚：etcd 里的数据正是用户要的，
	// apiserver 未就绪应排障而不是退回旧数据。
	step = o.Report.Step("启动 kube-apiserver 并等待就绪")
	if o.Local.MemberCount > 1 {
		// 多成员恢复：不能在成员尚未全部恢复时重新打开写入入口。保持停止，
		// 由运维在最后统一启动。etcd 的并发写入由前面的 --cluster-quiesced
		// 门禁与这条“不自动启动”共同保证。
		res.Warnings = append(res.Warnings,
			"多成员恢复：本命令不会自动启动 kube-apiserver；请在全部成员恢复完成后，在所有 master 上手动 systemctl start kube-apiserver")
		o.Report.Warnf("%s", res.Warnings[len(res.Warnings)-1])
	} else if st.apiStopped {
		if err := o.Services.Action(ctx, apiUnit, "start"); err != nil {
			step(err)
			return fmt.Errorf("%w；etcd 已恢复，请手工执行 systemctl start %s", err, apiUnit)
		}
		st.apiStopped = false
		if err := o.waitAPIServer(ctx); err != nil {
			if o.Local.MemberCount > 1 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("apiserver 已启动，但 %s 内未就绪：等待其余成员恢复形成 quorum（%v）", MultiMemberHealthTimeout, err))
				o.Report.Warnf("%s", res.Warnings[len(res.Warnings)-1])
			} else {
				step(err)
				return fmt.Errorf("%w；etcd 已恢复，apiserver 未就绪：用 journalctl -u kube-apiserver 排查；恢复前数据目录保留在 %s", err, backup)
			}
		}
	}
	step(nil)

	res.Restored = true
	return nil
}

// failWithRollback 在 etcd 尚未健康前失败时回滚到旧数据目录，并补上手工恢复指引。
func (o *RestoreOptions) failWithRollback(ctx context.Context, st *restoreState, res *RestoreResult, ts, backup string, cause error) error {
	// 失败常常正是因为 ctx 被取消/超时（例如 waitEtcd 的 Poll 返回
	// context.Canceled）。回滚与兜底启动必须脱离这个已取消的 ctx，否则
	// systemctl stop/start 立即返回 context.Canceled，旧数据目录放不回去。
	cleanupCtx, cancel := o.cleanupContext(ctx)
	defer cancel()
	if rbErr := o.rollback(cleanupCtx, st, res, ts); rbErr != nil {
		return fmt.Errorf("%v；回滚旧数据目录也失败：%v。旧数据仍保留在 %s，手工恢复：systemctl stop %s && mv %s %s && systemctl start %s；再 systemctl start %s",
			cause, rbErr, backup, o.Local.ServiceName, backup, o.Local.DataDir, o.Local.ServiceName, constants.ComponentAPIServer+".service")
	}
	return fmt.Errorf("%v；已回滚到恢复前的数据目录（%s 保留供回退），apiserver 将重新启动", cause, backup)
}

// cleanupContext 返回回滚/兜底启动使用的独立上下文：它保留 ctx 的值，
// 但不受调用方取消信号或 deadline 影响。超时预算覆盖一次 etcd + apiserver
// 健康等待以及 systemctl/文件操作。调用方取消是常态（Ctrl-C、--timeout），
// 不能让清理逻辑因此半途而废。
func (o *RestoreOptions) cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := o.EtcdHealthTimeout + o.APIServerTimeout + 2*time.Minute
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// rollback 把旧数据目录放回去并重新启动 etcd；恢复过程产生的目录不删除，改名留给排查。
func (o *RestoreOptions) rollback(ctx context.Context, st *restoreState, res *RestoreResult, ts string) error {
	o.Report.Warnf("回滚：把恢复前的数据目录放回 %s", o.Local.DataDir)
	// etcd 可能已被 start 拉起并在新目录上 crash-loop：先停，再换目录。
	if err := o.Services.Action(ctx, o.Local.ServiceName, "stop"); err != nil {
		return fmt.Errorf("停止 etcd 失败，无法安全换回数据目录: %w", err)
	}
	// etcdutl 失败也可能留下半成品目录（WAL 已建、db 未写完），所以只要目标存在就移开。
	if _, err := o.FS.Stat(o.Local.DataDir); err == nil {
		failed := o.Local.DataDir + ".restored-" + ts
		if err := o.FS.Rename(o.Local.DataDir, failed); err != nil {
			return fmt.Errorf("移开恢复出的数据目录失败: %w", err)
		}
		res.FailedDataDir = failed
		o.Report.Infof("恢复出的数据目录已移到 %s（供排查）", failed)
	}
	if st.oldDir != "" {
		if err := o.FS.Rename(st.oldDir, o.Local.DataDir); err != nil {
			return fmt.Errorf("放回旧数据目录失败（旧数据仍在 %s）: %w", st.oldDir, err)
		}
	}
	if st.etcdWasActive {
		if err := o.Services.Action(ctx, o.Local.ServiceName, "start"); err != nil {
			return fmt.Errorf("用旧数据目录重新启动 etcd 失败: %w", err)
		}
		if err := o.waitEtcd(ctx); err != nil {
			o.Report.Warnf("etcd 已用旧数据目录启动，但未在 %s 内健康：%v", o.EtcdHealthTimeout, err)
		}
	}
	res.RolledBack = true
	return nil
}

// ensureAPIServer 是恢复流程的兜底：只要 apiserver 是本命令停的，就在返回前拉起来。
func (o *RestoreOptions) ensureAPIServer(ctx context.Context, st *restoreState) {
	if !st.apiStopped {
		return
	}
	apiUnit := constants.ComponentAPIServer + ".service"
	if err := o.Services.Action(ctx, apiUnit, "start"); err != nil {
		o.Report.Warnf("kube-apiserver 未能自动拉起：%v；请手工执行 systemctl start %s", err, apiUnit)
		return
	}
	st.apiStopped = false
	o.Report.Infof("已重新启动 %s", apiUnit)
	if err := o.waitAPIServer(ctx); err != nil {
		o.Report.Warnf("%s 已启动但未在 %s 内就绪：%v", apiUnit, o.APIServerTimeout, err)
	}
}

// waitEtcd 轮询本机 etcd 的 /health（metrics 端口 2381）。
func (o *RestoreOptions) waitEtcd(ctx context.Context) error {
	if o.Health == nil {
		return nil
	}
	h := controlplane.ComponentHealth(controlplane.ComponentEtcd, 0)
	timeout := o.EtcdHealthTimeout
	if o.Local.MemberCount > 1 {
		timeout = MultiMemberHealthTimeout
	}
	return phase.Poll(ctx, phase.PollOptions{Timeout: timeout, Interval: o.PollInterval, Sleep: o.Sleep}, func() (bool, error) {
		err := o.Health.Check(ctx, h)
		return err == nil, err
	})
}

// waitAPIServer 轮询本机 kube-apiserver 的 /readyz。
func (o *RestoreOptions) waitAPIServer(ctx context.Context) error {
	if o.Health == nil {
		return nil
	}
	h := controlplane.ComponentHealth(controlplane.ComponentAPIServer, o.APIServerPort)
	timeout := o.APIServerTimeout
	if o.Local.MemberCount > 1 {
		timeout = MultiMemberHealthTimeout
	}
	return phase.Poll(ctx, phase.PollOptions{Timeout: timeout, Interval: o.PollInterval, Sleep: o.Sleep}, func() (bool, error) {
		err := o.Health.Check(ctx, h)
		return err == nil, err
	})
}

// plan 返回 dry-run 要打印的步骤清单。
func (o *RestoreOptions) plan(res *RestoreResult) []string {
	ts := "<时间戳>"
	return []string{
		"停止 " + constants.ComponentAPIServer + ".service（恢复期间不允许任何写入）",
		"停止 " + o.Local.ServiceName,
		"把 " + o.Local.DataDir + " 改名为 " + o.Local.DataDir + ".pre-restore-" + ts + "（保留，供回退）",
		o.Utl.Path + " snapshot restore " + o.File + " --data-dir " + o.Local.DataDir + " --name " + o.Local.NodeName +
			" --initial-cluster " + o.Local.InitialClusterString() + " --initial-advertise-peer-urls " + o.Local.PeerURL,
		"启动 " + o.Local.ServiceName + " 并等待 " + controlplane.ComponentHealth(controlplane.ComponentEtcd, 0).URL(),
		"启动 " + constants.ComponentAPIServer + ".service 并等待 " + controlplane.ComponentHealth(controlplane.ComponentAPIServer, o.APIServerPort).URL(),
	}
}

// multiMemberNotes 生成多成员恢复的逐步指引。
func multiMemberNotes(o *RestoreOptions, vr *VerifyResult) []string {
	name := o.Local.NodeName
	return []string{
		"多成员集群恢复指引（以下前提必须在所有 master 上完成）：",
		"0. 先在全部 master 上 systemctl stop kube-apiserver 并确认没有写入流量，然后才可加 --cluster-quiesced；在全部成员恢复完成前不要启动任何 apiserver",
		"1. 把同一份快照 " + o.File + "（" + vr.SHA256 + "）复制到每个 master；任一成员用了不同快照会导致 cluster ID 不一致、无法组成集群",
		"2. 在每个 master 上依次执行 kphase etcd snapshot restore " + o.File + " --force --cluster-quiesced（本机 " + name + " 本次已完成；其余成员执行前请先在该成员上执行）",
		"3. 前几个成员的 etcd 会等待其余成员形成 quorum；本命令不会自动启动 kube-apiserver，这是有意的停写保护",
		"4. 全部成员恢复后，在各 master 启动 kube-apiserver，再用 kphase status 与 etcdctl endpoint health 确认集群健康",
	}
}

// withDefaults 补齐可选依赖。
func (o *RestoreOptions) withDefaults() (*RestoreOptions, error) {
	if o == nil || o.File == "" {
		return nil, errors.New("快照路径为空")
	}
	if o.Local == nil {
		return nil, errors.New("需要本机身份（Local）：请先解析 cluster.yaml 与 node.yaml")
	}
	if o.Store == nil {
		o.Store = NewOSStore()
	}
	if o.Utl.Path == "" {
		p, err := ResolveEtcdUtl(o.BinDir)
		if err != nil {
			return nil, err
		}
		o.Utl.Path = p
	}
	if o.FS == nil {
		o.FS = NewOSFileSystem()
	}
	if o.Services == nil {
		o.Services = systemd.DefaultManager()
	}
	if o.Health == nil {
		o.Health = controlplane.NewHTTPChecker()
	}
	if o.EtcdHealthTimeout <= 0 {
		o.EtcdHealthTimeout = DefaultEtcdHealthTimeout
	}
	if o.APIServerTimeout <= 0 {
		o.APIServerTimeout = DefaultAPIServerTimeout
	}
	if o.PollInterval <= 0 {
		o.PollInterval = DefaultRestorePollInterval
	}
	if o.APIServerPort <= 0 {
		o.APIServerPort = constants.APIServerPort
	}
	if o.Report == nil {
		o.Report = output.Discard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o, nil
}

// displayID 把空 clusterID 渲染为可见占位。
func displayID(id string) string {
	if strings.TrimSpace(id) == "" {
		return "（未记录）"
	}
	return id
}
