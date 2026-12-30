package etcdbackup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
	"github.com/onmk613/kphase/internal/util/waitx"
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
		return res, fmt.Errorf("snapshot validation failed, refusing to restore: %w", err)
	}
	res.Revision = vr.Revision

	// 闸门 2：clusterID。没有 meta 的快照无法证明来源，同样要求 --force。
	switch {
	case vr.Meta == nil:
		if !o.Force {
			return res, errors.New("refusing to restore: the snapshot has no .meta.json, so it cannot be confirmed to come from this cluster; add --force once you have verified it")
		}
		res.Warnings = append(res.Warnings, "the snapshot has no .meta.json; clusterID verification was skipped because of --force")
	case vr.Meta.ClusterID == "" || vr.Meta.ClusterID != o.Local.ClusterID:
		if !o.Force {
			return res, fmt.Errorf("refusing to restore: the snapshot is from cluster %q, but this host's cluster ID is %q; snapshots from another cluster carry a different PKI, so objects will not match the certificates after restore. Add --force to restore anyway",
				displayID(vr.Meta.ClusterID), o.Local.ClusterID)
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf("snapshot clusterID %q does not match this host's %q; continuing because of --force", vr.Meta.ClusterID, o.Local.ClusterID))
	default:
		res.ClusterIDMatched = true
	}

	// 闸门 3：多成员。恢复期间集群不可用，且每个成员必须用同一份快照依次恢复。
	if o.Local.MemberCount > 1 {
		if !o.Force {
			return res, fmt.Errorf("refusing to restore: the cluster has %d stacked etcd members configured (%s). A multi-member restore takes the cluster offline, and every member must be restored sequentially from the same snapshot so the cluster ID matches; add --force once you understand this",
				o.Local.MemberCount, strings.Join(o.Local.Provider.ConfiguredNames(), ", "))
		}
		if !o.ClusterQuiesced {
			msg := "refusing to restore: before a multi-member etcd restore, stop kube-apiserver on every master (this command only stops the local one); " +
				"add --cluster-quiesced and rerun once you confirm the other apiservers no longer accept writes; otherwise later member restores will overwrite committed data with the old snapshot"
			if !o.DryRun {
				return res, errors.New(msg)
			}
			res.Warnings = append(res.Warnings, "dry-run: "+msg+" (a real run requires --cluster-quiesced)")
		}
		res.Notes = multiMemberNotes(o, vr)
		for _, n := range res.Notes {
			o.Report.Warnf("%s", n)
		}
	}

	if o.DryRun {
		res.Plan = o.plan(res)
		o.Report.Infof("dry-run: would run the following steps on %s (this host will not be modified)", o.Local.NodeName)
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
	// 拉回来。控制面在 kphase 里是 systemd unit，所以不存在
	// “把 manifest 移回”的问题，等价动作就是重新 start unit。
	defer o.finishRestore(ctx, st)

	ts := fsutil.Timestamp(o.Now())
	backup := o.Local.DataDir + ".pre-restore-" + ts

	// 在停任何服务、做任何变更之前确认数据目录状态。
	dataDirExists, err := o.checkDataDirBeforeRestore()
	if err != nil {
		return err
	}
	if err := o.stopAPIServerForRestore(ctx, st); err != nil {
		return err
	}
	if err := o.stopEtcdForRestore(ctx, st); err != nil {
		return err
	}
	if err := o.preserveOldDataDir(res, st, backup, dataDirExists); err != nil {
		return o.abortBeforeDataDirSwap(ctx, st, err)
	}
	if err := o.restoreSnapshot(ctx, res, st, ts, backup); err != nil {
		return err
	}
	if err := o.startEtcdAfterRestore(ctx, res, st, ts, backup); err != nil {
		return err
	}
	if err := o.startAPIServerAfterRestore(ctx, res, st, backup); err != nil {
		return err
	}
	res.Restored = true
	return nil
}

// finishRestore 在恢复流程的任何返回路径上处理 apiserver：多成员集群保持停止
// （由运维在全部成员恢复完成后统一启动），单成员则拉回本命令停掉的服务。
func (o *RestoreOptions) finishRestore(ctx context.Context, st *restoreState) {
	if o.Local.MemberCount > 1 {
		// 多成员恢复必须保持所有 apiserver 停止，直到全部成员都用同一份
		// 快照恢复完。中途重启会让已恢复的 etcd 重新形成 quorum 并接收
		// 写入，随后又被下一个成员的旧快照覆盖。由运维在全部完成后启动。
		if st.apiStopped {
			o.Report.Warnf("multi-member restore: keep the local kube-apiserver stopped; after all members are restored, run systemctl start kube-apiserver on each host")
		}
		return
	}
	cleanupCtx, cancel := o.cleanupContext(ctx)
	defer cancel()
	o.ensureAPIServer(cleanupCtx, st)
}

// checkDataDirBeforeRestore 在停任何服务之前确认 etcd 数据目录是否存在。
// 只有 os.ErrNotExist 才能当作“没有旧数据目录”；权限/IO 等 Stat 错误如果被
// 当成不存在，后续可能直接把恢复结果写进旧目录，回滚时还会把它当成恢复目录移走。
func (o *RestoreOptions) checkDataDirBeforeRestore() (bool, error) {
	if _, err := o.FS.Stat(o.Local.DataDir); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("failed to check etcd data directory %s before restore: %w; refusing to stop services or modify anything until the path can be read (fix the permissions or I/O error and retry)", o.Local.DataDir, err)
	}
	return false, nil
}

// stopAPIServerForRestore 步骤 1：停 apiserver，恢复期间不能有任何客户端往 etcd 写入。
func (o *RestoreOptions) stopAPIServerForRestore(ctx context.Context, st *restoreState) error {
	apiUnit := constants.ComponentAPIServer + ".service"
	step := o.Report.Step("stop kube-apiserver")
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
		o.Report.Debugf("%s was not running before the restore and will not be started automatically", apiUnit)
	}
	step(nil)
	return nil
}

// stopEtcdForRestore 步骤 2：停 etcd。
func (o *RestoreOptions) stopEtcdForRestore(ctx context.Context, st *restoreState) error {
	etcdUnit := o.Local.ServiceName
	step := o.Report.Step("stop etcd")
	etcdActive, err := o.Services.IsActive(ctx, etcdUnit)
	if err != nil {
		step(err)
		return err
	}
	st.etcdWasActive = etcdActive
	if err := o.Services.Action(ctx, etcdUnit, "stop"); err != nil {
		step(err)
		return fmt.Errorf("%w; kube-apiserver will be restarted before returning; verify systemd is available and rerun", err)
	}
	step(nil)
	return nil
}

// preserveOldDataDir 步骤 3：旧数据目录改名保留，不删除，回退只差一次 rename。
func (o *RestoreOptions) preserveOldDataDir(res *RestoreResult, st *restoreState, backup string, exists bool) error {
	step := o.Report.Step("preserve old data directory")
	if exists {
		if err := o.FS.Rename(o.Local.DataDir, backup); err != nil {
			step(err)
			return err
		}
		st.oldDir = backup
		res.PreviousDataDir = backup
		o.Report.Debugf("old data directory renamed to %s", backup)
	} else {
		o.Report.Warnf("data directory %s does not exist: restoring directly to that path", o.Local.DataDir)
	}
	step(nil)
	return nil
}

// abortBeforeDataDirSwap 处理“旧数据目录尚未改名成功”的失败：数据没有变化，
// 只需把本命令停掉的 etcd 拉回来。此时不能走 rollback：那个流程会把当前
// DataDir 当成恢复出的目录移走，而它仍是唯一的旧数据。apiserver 由
// finishRestore 统一恢复（多成员集群按约定保持停止）。
func (o *RestoreOptions) abortBeforeDataDirSwap(ctx context.Context, st *restoreState, cause error) error {
	if !st.etcdWasActive {
		return cause
	}
	cleanupCtx, cancel := o.cleanupContext(ctx)
	defer cancel()
	if err := o.Services.Action(cleanupCtx, o.Local.ServiceName, "start"); err != nil {
		return fmt.Errorf("%w; %s was stopped and could not be restarted with the unchanged data directory: %v; recover manually: systemctl start %s && kphase status",
			cause, o.Local.ServiceName, err, o.Local.ServiceName)
	}
	if err := o.waitEtcd(cleanupCtx); err != nil {
		return fmt.Errorf("%w; %s was restarted with the unchanged data directory but is not healthy: %v; inspect journalctl -u %s and kphase status",
			cause, o.Local.ServiceName, err, o.Local.ServiceName)
	}
	return fmt.Errorf("%w; the old etcd data directory is unchanged and %s has been restarted", cause, o.Local.ServiceName)
}

// restoreSnapshot 步骤 4：etcdutl snapshot restore，并把数据目录权限收敛到 0700。
func (o *RestoreOptions) restoreSnapshot(ctx context.Context, res *RestoreResult, st *restoreState, ts, backup string) error {
	step := o.Report.Step("etcdutl snapshot restore")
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
		o.Report.Warnf("failed to set permissions on %s to 0700 (continuing): %v", o.Local.DataDir, err)
	}
	step(nil)
	return nil
}

// startEtcdAfterRestore 步骤 5：启动 etcd 并等待 /health。
func (o *RestoreOptions) startEtcdAfterRestore(ctx context.Context, res *RestoreResult, st *restoreState, ts, backup string) error {
	step := o.Report.Step("start etcd and wait for health")
	if err := o.Services.Action(ctx, o.Local.ServiceName, "start"); err != nil {
		step(err)
		return o.failWithRollback(ctx, st, res, ts, backup, err)
	}
	if err := o.waitEtcd(ctx); err != nil {
		if o.Local.MemberCount > 1 {
			// 多成员：本机恢复后其余成员还没恢复就没有 quorum，等不到健康是预期；
			// 数据本身已校验通过，不回滚。
			res.Warnings = append(res.Warnings, fmt.Sprintf("local etcd has started but is not healthy within %s: a multi-member cluster needs the other members restored from the same snapshot and started before quorum is available (%v)", MultiMemberHealthTimeout, err))
			o.Report.Warnf("%s", res.Warnings[len(res.Warnings)-1])
		} else {
			step(err)
			return o.failWithRollback(ctx, st, res, ts, backup, err)
		}
	}
	step(nil)
	return nil
}

// startAPIServerAfterRestore 步骤 6：启动 apiserver 并等待 /readyz。此时不再
// 回滚：etcd 里的数据正是用户要的，apiserver 未就绪应排障而不是退回旧数据。
func (o *RestoreOptions) startAPIServerAfterRestore(ctx context.Context, res *RestoreResult, st *restoreState, backup string) error {
	step := o.Report.Step("start kube-apiserver and wait for readiness")
	if o.Local.MemberCount > 1 {
		// 多成员恢复：不能在成员尚未全部恢复时重新打开写入入口。保持停止，
		// 由运维在最后统一启动。etcd 的并发写入由前面的 --cluster-quiesced
		// 门禁与这条“不自动启动”共同保证。
		res.Warnings = append(res.Warnings,
			"multi-member restore: this command will not start kube-apiserver automatically; after all members are restored, run systemctl start kube-apiserver manually on every master")
		o.Report.Warnf("%s", res.Warnings[len(res.Warnings)-1])
		step(nil)
		return nil
	}
	if st.apiStopped {
		apiUnit := constants.ComponentAPIServer + ".service"
		if err := o.Services.Action(ctx, apiUnit, "start"); err != nil {
			step(err)
			return fmt.Errorf("%w; etcd has been restored; manually run systemctl start %s", err, apiUnit)
		}
		st.apiStopped = false
		if err := o.waitAPIServer(ctx); err != nil {
			step(err)
			return fmt.Errorf("%w; etcd has been restored but kube-apiserver is not ready: investigate with journalctl -u kube-apiserver; the pre-restore data directory is kept at %s", err, backup)
		}
	}
	step(nil)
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
		return fmt.Errorf("%v; rolling back the old data directory also failed: %v. The old data is still at %s; recover manually: systemctl stop %s && mv %s %s && systemctl start %s; then systemctl start %s",
			cause, rbErr, backup, o.Local.ServiceName, backup, o.Local.DataDir, o.Local.ServiceName, constants.ComponentAPIServer+".service")
	}
	return fmt.Errorf("%v; rolled back to the pre-restore data directory (%s is kept for fallback); kube-apiserver will be restarted", cause, backup)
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
	o.Report.Warnf("rollback: restore the pre-restore data directory to %s", o.Local.DataDir)
	// etcd 可能已被 start 拉起并在新目录上 crash-loop：先停，再换目录。
	if err := o.Services.Action(ctx, o.Local.ServiceName, "stop"); err != nil {
		return fmt.Errorf("failed to stop etcd; cannot safely switch back the data directory: %w", err)
	}
	// etcdutl 失败也可能留下半成品目录（WAL 已建、db 未写完），所以只要目标存在就移开。
	if _, statErr := o.FS.Stat(o.Local.DataDir); statErr == nil {
		failed := o.Local.DataDir + ".restored-" + ts
		if err := o.FS.Rename(o.Local.DataDir, failed); err != nil {
			return fmt.Errorf("failed to move the restored data directory aside: %w", err)
		}
		res.FailedDataDir = failed
		o.Report.Infof("restored data directory moved to %s (for investigation)", failed)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("failed to check the restored data directory %s before rollback: %w", o.Local.DataDir, statErr)
	}
	if st.oldDir != "" {
		if err := o.FS.Rename(st.oldDir, o.Local.DataDir); err != nil {
			return fmt.Errorf("failed to move the old data directory back (old data is still at %s): %w", st.oldDir, err)
		}
	}
	if st.etcdWasActive {
		if err := o.Services.Action(ctx, o.Local.ServiceName, "start"); err != nil {
			return fmt.Errorf("failed to restart etcd with the old data directory: %w", err)
		}
		if err := o.waitEtcd(ctx); err != nil {
			o.Report.Warnf("etcd started with the old data directory but is not healthy within %s: %v", o.EtcdHealthTimeout, err)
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
		o.Report.Warnf("failed to start kube-apiserver automatically: %v; run systemctl start %s manually", err, apiUnit)
		return
	}
	st.apiStopped = false
	o.Report.Infof("restarted %s", apiUnit)
	if err := o.waitAPIServer(ctx); err != nil {
		o.Report.Warnf("%s has started but is not ready within %s: %v", apiUnit, o.APIServerTimeout, err)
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
	return waitx.Poll(ctx, waitx.Options{Timeout: timeout, Interval: o.PollInterval, Sleep: o.Sleep}, func() (bool, error) {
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
	return waitx.Poll(ctx, waitx.Options{Timeout: timeout, Interval: o.PollInterval, Sleep: o.Sleep}, func() (bool, error) {
		err := o.Health.Check(ctx, h)
		return err == nil, err
	})
}

// plan 返回 dry-run 要打印的步骤清单。
func (o *RestoreOptions) plan(_ *RestoreResult) []string {
	ts := "<timestamp>"
	return []string{
		"stop " + constants.ComponentAPIServer + ".service (no writes are allowed during restore)",
		"stop " + o.Local.ServiceName,
		"rename " + o.Local.DataDir + " to " + o.Local.DataDir + ".pre-restore-" + ts + " (kept for fallback)",
		o.Utl.Path + " snapshot restore " + o.File + " --data-dir " + o.Local.DataDir + " --name " + o.Local.NodeName +
			" --initial-cluster " + o.Local.InitialClusterString() + " --initial-advertise-peer-urls " + o.Local.PeerURL,
		"start " + o.Local.ServiceName + " and wait for " + controlplane.ComponentHealth(controlplane.ComponentEtcd, 0).URL(),
		"start " + constants.ComponentAPIServer + ".service and wait for " + controlplane.ComponentHealth(controlplane.ComponentAPIServer, o.APIServerPort).URL(),
	}
}

// multiMemberNotes 生成多成员恢复的逐步指引。
func multiMemberNotes(o *RestoreOptions, vr *VerifyResult) []string {
	name := o.Local.NodeName
	return []string{
		"multi-member cluster restore guide (these prerequisites must be met on every master):",
		"0. On every master, run systemctl stop kube-apiserver and confirm there is no write traffic before passing --cluster-quiesced; do not start any apiserver until all members are restored",
		"1. Copy the same snapshot " + o.File + " (" + vr.SHA256 + ") to every master; if any member uses a different snapshot the cluster ID will not match and the cluster cannot form",
		"2. On every master, run kphase etcd snapshot restore " + o.File + " --force --cluster-quiesced in turn (this host, " + name + ", is already done; run it on each remaining member before continuing)",
		"3. The first etcd members will wait for the rest to form quorum; this command intentionally does not start kube-apiserver to prevent writes",
		"4. Once all members are restored, start kube-apiserver on each master and verify cluster health with kphase status and etcdctl endpoint health",
	}
}

// withDefaults 补齐可选依赖。
func (o *RestoreOptions) withDefaults() (*RestoreOptions, error) {
	if o == nil || o.File == "" {
		return nil, errors.New("snapshot path is empty")
	}
	if o.Local == nil {
		return nil, errors.New("local identity (Local) is required: resolve cluster.yaml and node.yaml first")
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
		return "(not recorded)"
	}
	return id
}
