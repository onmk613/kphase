package reset

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/safepath"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// Step 是 reset 的五个步骤之一（顺序与语义见 doc.go）。
type Step string

// reset 的五步（顺序即执行顺序，不可调整）。
const (
	// StepControlPlane：停止并禁用控制面 unit。
	StepControlPlane Step = "control-plane"
	// StepKubelet：停止 kubelet、用 ctr 停止容器、卸载 kubelet 数据目录下的挂载点。
	StepKubelet Step = "kubelet"
	// StepNetwork：原生网络清理。
	StepNetwork Step = "network"
	// StepData：备份 PKI 后删除配置与数据目录。
	StepData Step = "data"
	// StepRuntime：还原主机初始化（--purge 时最后删除 kphase 根目录）。
	StepRuntime Step = "runtime"
)

// StepResult 是单个步骤的执行结果。
type StepResult struct {
	Step  Step   `json:"step"`
	Done  bool   `json:"done"`
	Error string `json:"error,omitempty"`
}

// Deps 是 reset 的全部可注入依赖。
// 未设置的字段由 DefaultDeps 补齐（linux 是真实实现，其他平台报错）。
type Deps struct {
	// Runner 执行 systemctl / ctr / ipset。
	Runner execx.Runner
	// Host 是文件系统与挂载点端口。
	Host HostFS
	// Network 是原生网络清理器。
	Network NetworkCleaner
	// HostInit 还原主机初始化改动。
	HostInit HostInitReverter
}

// DefaultDeps 返回当前平台的默认依赖；report 会传给会输出进度的实现。
func DefaultDeps(report output.Reporter) Deps {
	runner := execx.Default()
	return Deps{
		Runner:   runner,
		Host:     NewHostFS(),
		Network:  NewNetworkCleaner(report),
		HostInit: newHostInitReverter(report),
	}
}

// Options 是 Reset 的全部开关。
type Options struct {
	// Paths 解析所有目标路径。
	Paths constants.Paths
	// KeepData 保留 etcd 与 kubelet 数据目录（CLI：--keep-data）。
	KeepData bool
	// KeepHostInit 不还原主机初始化改动（CLI：--keep-hostinit）。
	KeepHostInit bool
	// Purge 连运行二进制、CNI 插件、containerd 数据/配置与 /usr/local/kphase 一起删除。
	// CLI：--purge；与 KeepData/KeepHostInit 互斥。
	Purge bool
	// ContainerdDataDir 是 containerd 数据目录（--purge 时删除）；空值用默认值。
	ContainerdDataDir string
	// CNIPlugin 是集群配置里的 network.plugin。reset 只删这个 plugin 对应的
	// kphase 自管 CNI 文件；空值/未知值跳过 CNI 配置清理，绝不整目录删第三方 CNI。
	CNIPlugin string
	// DryRun 只输出将要删除的清单，不执行任何会改主机的动作。
	DryRun bool
	// Report 接收进度消息。
	Report output.Reporter
	// Now 可注入（备份目录名用它的时间戳）。
	Now func() time.Time
	// Deps 可注入依赖；零值字段用平台默认实现补齐。
	Deps Deps
}

// withDefaults 补齐默认值，并在动手之前校验所有来自配置的目标：
// 数据目录只要有一个不合法就返回错误——reset 的每一步都是破坏性的，
// 不能带着"按默认目录清理"的猜测继续。
func (o *Options) withDefaults() (*Options, error) {
	if o == nil {
		return nil, fmt.Errorf("reset: Options 为空")
	}
	cp := *o
	if cp.Report == nil {
		cp.Report = output.Discard()
	}
	if cp.Now == nil {
		cp.Now = time.Now
	}
	if cp.ContainerdDataDir == "" {
		cp.ContainerdDataDir = "/var/lib/containerd"
	}
	// 守卫只做"拒绝"不做"修正"（见 internal/safepath）：数据目录整体交给
	// RemoveAll，必须是受管目录。
	targets := []string{cp.Paths.Kubernetes(), cp.Paths.Kphase()}
	if !cp.KeepData {
		targets = append(targets, cp.Paths.Kubelet(), cp.Paths.EtcdData())
	}
	targets = append(targets, cp.Paths.Resolve(cp.ContainerdDataDir))
	if err := assertRemovableAll(cp.Paths, targets...); err != nil {
		return nil, err
	}

	defaults := DefaultDeps(cp.Report)
	if cp.Deps.Runner == nil {
		cp.Deps.Runner = defaults.Runner
	}
	if cp.Deps.Host == nil {
		cp.Deps.Host = defaults.Host
	}
	if cp.Deps.Network == nil {
		cp.Deps.Network = defaults.Network
	}
	if cp.Deps.HostInit == nil {
		cp.Deps.HostInit = defaults.HostInit
	}
	return &cp, nil
}

// logicalPath 把路径前缀（Paths.Root）下的路径还原成生产路径；Root 为空时原样返回。
// safepath 的守卫只认生产布局（/etc/kubernetes，而不是 /tmp/x/etc/kubernetes），
// 因此校验前必须先去掉 Root 前缀，调用方与生产才会得到同一个判定。
func logicalPath(paths constants.Paths, target string) (string, error) {
	if paths.Root == "" {
		return target, nil
	}
	rel, err := filepath.Rel(paths.Root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径 %q 不在根目录 %s 之下", target, paths.Root)
	}
	return "/" + filepath.ToSlash(rel), nil
}

// assertRemovable 校验一个（可能带路径前缀的）目标可以作为 RemoveAll 的目标。
func assertRemovable(paths constants.Paths, target string) error {
	logical, err := logicalPath(paths, target)
	if err != nil {
		return err
	}
	if err := safepath.AssertRemovable(logical); err != nil {
		return err
	}
	return nil
}

// assertRemovableAll 逐个校验删除目标，返回第一个失败项。
func assertRemovableAll(paths constants.Paths, targets ...string) error {
	for _, target := range targets {
		if err := assertRemovable(paths, target); err != nil {
			return err
		}
	}
	return nil
}

// Result 是 reset 的执行结果。
// 它是 dry-run 与真实执行的统一输出：DryRun 时 Deleted 为空、WouldDelete 是
// 完整清单；真实执行时反过来。
type Result struct {
	// DryRun 表示本次是演练。
	DryRun bool `json:"dryRun,omitzero"`
	// Purge 表示本次包含二进制/CNI/运行时配置与数据目录的彻底清理。
	Purge bool `json:"purge,omitzero"`
	// BackupBase 是本次 PKI 备份根目录（<kphase-root>/backup）。
	BackupBase string `json:"backupBase,omitempty"`
	// Steps 是五个步骤的执行结果。
	Steps []StepResult `json:"steps"`
	// BackupDir 是本次 PKI 备份目录（/usr/local/kphase/backup/<ts>）。
	BackupDir string `json:"backupDir,omitempty"`
	// Deleted 是实际删除的路径。
	Deleted []string `json:"deleted,omitempty"`
	// WouldDelete 是 dry-run 下"将会删除"的路径清单。
	WouldDelete []string `json:"wouldDelete,omitempty"`
	// Skipped 是因开关（--keep-data/--keep-hostinit）而跳过的动作。
	Skipped []string `json:"skipped,omitempty"`
	// Network 是网络清理清单（dry-run 与真实执行都填）。
	Network NetworkTargets `json:"network"`
	// NetworkErrors 是未清理成功的网络项（不阻塞数据删除，但会返回错误）。
	NetworkErrors []string `json:"networkErrors,omitempty"`
	// Warnings 是需要人工留意的提示（例如主机初始化无法完全还原）。
	Warnings []string `json:"warnings,omitempty"`
}

// Run 执行 reset 的五步重置（步骤定义见 doc.go）。
// 语义：
// - 任何一步失败都会立即返回（含已删除内容的清单），不会继续往下删；
// - 第 4 步的 PKI 备份失败时绝不删除任何东西；
// - 网络清理失败不阻塞数据删除，但会在最后作为错误返回，退出码非零。
func Run(ctx context.Context, opts *Options) (*Result, error) {
	o, err := opts.withDefaults()
	if err != nil {
		return &Result{DryRun: opts.DryRun, Purge: opts.Purge, Network: DefaultNetworkTargets(opts.Paths, opts.CNIPlugin)}, err
	}
	res := &Result{DryRun: o.DryRun, Purge: o.Purge, Network: DefaultNetworkTargets(o.Paths, o.CNIPlugin)}
	if o.CNIPlugin == "" {
		res.Warnings = append(res.Warnings, "未读取到集群配置，无法确定 network.plugin：跳过 CNI 配置清理（避免误删第三方 CNI）")
	}

	steps := []struct {
		name Step
		fn   func(context.Context, *Options, *Result) error
	}{
		{StepControlPlane, stepControlPlane},
		{StepKubelet, stepKubelet},
		{StepNetwork, stepNetwork},
		{StepData, stepData},
		{StepRuntime, stepRuntime},
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		err := step.fn(ctx, o, res)
		res.Steps = append(res.Steps, StepResult{
			Step:  step.name,
			Done:  err == nil,
			Error: stringsx.ErrorString(err),
		})
		if err != nil {
			return res, fmt.Errorf("reset 第 %d 步 %s 失败: %w", len(res.Steps), step.name, err)
		}
	}
	if len(res.NetworkErrors) > 0 {
		// 网络步骤为了不阻塞数据删除而返回 nil，但结果里必须如实标记未完成。
		message := strings.Join(res.NetworkErrors, "；")
		markStepIncomplete(res, StepNetwork, message)
		return res, fmt.Errorf("reset 已完成，但网络清理未完全成功：%s", message)
	}
	return res, nil
}

// markStepIncomplete 把某个步骤的结果改为未完成（供延后汇总的错误使用）。
func markStepIncomplete(res *Result, step Step, message string) {
	for i := range res.Steps {
		if res.Steps[i].Step == step {
			res.Steps[i].Done = false
			res.Steps[i].Error = message
			return
		}
	}
}

// stepControlPlane 让控制面停下来。
func stepControlPlane(ctx context.Context, o *Options, res *Result) error {
	units := systemd.UnitController{Runner: o.Deps.Runner, Report: o.Report, DryRun: o.DryRun}
	for _, unit := range ControlPlaneUnits {
		if err := units.Stop(ctx, unit); err != nil {
			return err
		}
		if err := units.Disable(ctx, unit); err != nil {
			return err
		}
	}
	return nil
}

// stepKubelet 停 kubelet、停全部 Pod、卸载 kubelet 目录下的挂载点。
// kubelet 根目录本身是独立挂载点（数据盘）时不卸载它：卸载会让第 4 步的
// 删除落到空的父目录上，目录与挂载点都留给运维处理；这里只清空内容。
func stepKubelet(ctx context.Context, o *Options, res *Result) error {
	if o.DryRun {
		o.Report.Infof("将停止 %s", constants.ComponentKubelet+".service")
		o.Report.Infof("将用 ctr 停止 k8s.io namespace 下的全部容器")
		o.Report.Infof("将卸载 %s 下的挂载点", o.Paths.Kubelet())
		return nil
	}
	units := systemd.UnitController{Runner: o.Deps.Runner, Report: o.Report}
	if err := units.Stop(ctx, constants.ComponentKubelet+".service"); err != nil {
		return err
	}
	if o.Purge {
		if err := units.Disable(ctx, constants.ComponentKubelet+".service"); err != nil {
			return err
		}
	}
	pods := podStopper{Runner: o.Deps.Runner, Report: o.Report}
	if _, err := pods.StopAll(ctx); err != nil {
		// kubelet 已停；Pod 停不干净不应该阻止后面的清理，但必须吵。
		o.Report.Warnf("停止 Pod 未完全成功：%v", err)
		res.Warnings = append(res.Warnings, fmt.Sprintf("停止 Pod 未完全成功：%v", err))
	}
	mounts, err := o.Deps.Host.ListMounts(ctx, o.Paths.Kubelet())
	if err != nil {
		return err
	}
	kubeletRoot := o.Paths.Kubelet()
	for _, mount := range mounts {
		if mount == kubeletRoot {
			// 数据盘独立挂载：不卸载，也不删目录本身（见 stepData）。
			o.Report.Infof("%s 是独立挂载点：不卸载、不删除目录本身，只清空其中的内容", kubeletRoot)
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s 是独立挂载点，已保留挂载与目录本身", kubeletRoot))
			continue
		}
		if err := o.Deps.Host.Unmount(ctx, mount); err != nil {
			return err
		}
		o.Report.Infof("已卸载 %s", mount)
	}
	return nil
}

// kubeletRootMounted 报告 kubelet 根目录本身是否是一个挂载点；无法确定时按"不是"处理。
func kubeletRootMounted(ctx context.Context, o *Options) bool {
	mounts, err := o.Deps.Host.ListMounts(ctx, o.Paths.Kubelet())
	if err != nil {
		return false
	}
	for _, mount := range mounts {
		if mount == o.Paths.Kubelet() {
			return true
		}
	}
	return false
}

// stepNetwork 用原生实现清理 kphase 创建的网络状态。
func stepNetwork(ctx context.Context, o *Options, res *Result) error {
	if o.DryRun {
		o.Report.Infof("将清理以下网络状态（原生实现，不依赖组件二进制）：")
		for _, line := range res.Network.Describe() {
			o.Report.Infof("  - %s", line)
		}
		return nil
	}
	// 容器已在 stepKubelet 里用 ctr 停掉；这里直接清理网络，
	// 避免 kube-router 把刚删掉的 kphase0 网桥/ipset 又建回来。

	// 默认保留运行时：containerd 监视 /etc/cni/net.d，目录被删时会以
	// "cni conf dir is removed, stop watching" fatal 退出；先停 containerd，
	// 清理后再把空的 CNI 目录建回来，避免 203/EXEC 或 cni monitor 崩溃。
	// --purge 要删运行时本身，停完不重建任何目录。
	units := systemd.UnitController{Runner: o.Deps.Runner, Report: o.Report}
	if err := units.Stop(ctx, RuntimeUnitName); err != nil {
		o.Report.Warnf("停止 %s 失败，网络清理可能让它进入重启循环：%v", RuntimeUnitName, err)
		res.Warnings = append(res.Warnings, fmt.Sprintf("停止 %s 失败：%v", RuntimeUnitName, err))
	}
	if o.Purge {
		if err := units.Disable(ctx, RuntimeUnitName); err != nil {
			o.Report.Warnf("禁用 %s 失败：%v", RuntimeUnitName, err)
			res.Warnings = append(res.Warnings, fmt.Sprintf("禁用 %s 失败：%v", RuntimeUnitName, err))
		}
	}

	if err := o.Deps.Network.CleanNetwork(ctx, res.Network); err != nil {
		// 不阻塞数据删除；Run 会在最后把这段错误反映到网络步骤与返回值上。
		res.NetworkErrors = append(res.NetworkErrors, err.Error())
		o.Report.Warnf("网络清理未完全成功：%v", err)
	}
	if o.Purge {
		o.Report.Infof("网络清理完成")
		return nil
	}
	// 保留运行时的情况下，CNI 目录必须存在：containerd 启动时会读取它，
	// 目录被删除会直接 fatal；空目录只会让 CRI 暂时没有可用 CNI。
	for _, dir := range []string{o.Paths.CNIConfig(), o.Paths.CNIData()} {
		if err := fsutil.EnsureDir(dir, 0o755); err != nil {
			o.Report.Warnf("重建 CNI 目录 %s 失败：%v", dir, err)
			res.Warnings = append(res.Warnings, fmt.Sprintf("重建 CNI 目录 %s 失败：%v", dir, err))
		}
	}
	o.Report.Infof("网络清理完成")
	return nil
}

// stepData 备份 PKI 与静态加密配置后删除配置与数据目录。
// encryption/config.yaml 是 Secret 的解密密钥：只备份 PKI 不够，尤其在
// --keep-data 保留 etcd WAL 时，丢了它等于永久丢失已加密 Secret。
func stepData(ctx context.Context, o *Options, res *Result) error {
	backupBase := o.Paths.Backup()
	res.BackupBase = backupBase
	backupRoot := filepath.Join(backupBase, fsutil.Timestamp(o.Now()))
	pkiBackup := filepath.Join(backupRoot, "pki")
	encryptionBackup := filepath.Join(backupRoot, "encryption")
	encryptionDir := o.Paths.EncryptionConfig()
	targets, err := deletionList(o)
	if err != nil {
		return err
	}
	// 真正删除前的最后一道守卫：清单里的每个路径都必须是 kphase 可以整体
	// RemoveAll 的受管目录（/etc、/var/lib、含 ".." 的路径在这里被拒绝）。
	if err := assertRemovableAll(o.Paths, targets...); err != nil {
		return fmt.Errorf("拒绝执行删除: %w", err)
	}
	for _, path := range keptDataPaths(o) {
		res.Skipped = append(res.Skipped, "保留数据目录 "+path+"（--keep-data）")
	}

	if o.DryRun {
		o.Report.Infof("将把 %s 备份到 %s", o.Paths.PKI(), pkiBackup)
		if o.Deps.Host.Exists(encryptionDir) {
			o.Report.Infof("将把 %s 备份到 %s", encryptionDir, encryptionBackup)
		}
		if o.Purge {
			o.Report.Infof("--purge：PKI 与静态加密配置备份将随 %s 一起删除，不会保留（仅主机初始化还原失败时保留）", o.Paths.Kphase())
		}
		res.WouldDelete = append(res.WouldDelete, targets...)
		o.Report.Infof("将删除以下 %d 项：", len(targets))
		for _, path := range targets {
			o.Report.Infof("  - %s", path)
		}
		return nil
	}

	// 备份失败绝不允许继续删除。
	if o.Deps.Host.Exists(o.Paths.PKI()) {
		if err := o.Deps.Host.CopyTree(ctx, o.Paths.PKI(), pkiBackup); err != nil {
			return fmt.Errorf("备份 PKI 到 %s 失败，已中止删除: %w", pkiBackup, err)
		}
		res.BackupDir = backupRoot
		o.Report.Infof("已备份 PKI 到 %s%s", pkiBackup, purgeBackupNote(o))
	} else {
		res.Warnings = append(res.Warnings, fmt.Sprintf("PKI 目录 %s 不存在，跳过备份", o.Paths.PKI()))
		o.Report.Warnf("PKI 目录 %s 不存在，跳过备份", o.Paths.PKI())
	}
	if o.Deps.Host.Exists(encryptionDir) {
		if err := o.Deps.Host.CopyTree(ctx, encryptionDir, encryptionBackup); err != nil {
			return fmt.Errorf("备份静态加密配置到 %s 失败，已中止删除: %w", encryptionBackup, err)
		}
		res.BackupDir = backupRoot
		o.Report.Infof("已备份静态加密配置到 %s%s", encryptionBackup, purgeBackupNote(o))
	} else {
		o.Report.Debugf("静态加密配置目录 %s 不存在，跳过备份", encryptionDir)
	}

	for _, path := range targets {
		if o.Purge && path == o.Paths.Kphase() {
			// hostinit.json 还在里面；等第 5 步还原完主机改动再删。
			o.Report.Debugf("%s 延迟到 host-init 还原后删除", path)
			continue
		}
		if !o.Deps.Host.Exists(path) {
			o.Report.Debugf("%s 不存在，跳过", path)
			continue
		}
		if path == o.Paths.Kubelet() && kubeletRootMounted(ctx, o) {
			// 数据盘独立挂载：目录本身不能删（RemoveAll 会在挂载点上失败），
			// 只清空内容；挂载与目录留给运维。
			if err := removeChildren(ctx, o, res, path); err != nil {
				return err
			}
			o.Report.Infof("%s 是独立挂载点：已清空内容，未删除目录本身", path)
			continue
		}
		if err := o.Deps.Host.RemoveAll(ctx, path); err != nil {
			return err
		}
		res.Deleted = append(res.Deleted, path)
		o.Report.Infof("已删除 %s", path)
	}
	// 删除指向本机 admin.conf 的 ~/.kube/config 软链；用户自己的 kubeconfig
	// 不会被删除。
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		link := filepath.Join(home, ".kube", "config")
		if target, err := os.Readlink(link); err == nil &&
			filepath.Base(target) == constants.AdminKubeconfigName &&
			strings.Contains(filepath.ToSlash(target), "/etc/kubernetes/") {
			if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
				o.Report.Warnf("删除 %s 失败：%v", link, err)
			} else {
				o.Report.Infof("已删除 %s（指向 admin.conf 的软链）", link)
			}
		}
	}
	// 备份只保留最近若干份：退役节点/长期 reset 不应无限堆积旧 CA/加密材料。
	if err := fsutil.PruneTimestampedDirs(o.Paths.Backup(), fsutil.DefaultBackupKeep); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("清理旧备份失败：%v", err))
		o.Report.Warnf("清理旧备份失败：%v", err)
	}
	// unit 文件消失后刷新 systemd，避免残留的 failed 状态。
	if o.Deps.Runner != nil {
		if _, err := o.Deps.Runner.Run(ctx, "systemctl", "daemon-reload"); err != nil {
			o.Report.Warnf("systemctl daemon-reload 失败：%v", err)
		}
	}
	return nil
}

// purgeBackupNote 是 --purge 下备份日志的后缀：明确告诉运维备份不会保留。
func purgeBackupNote(o *Options) string {
	if !o.Purge {
		return ""
	}
	return fmt.Sprintf("（--purge：该备份将随 %s 一起删除，不会保留）", o.Paths.Kphase())
}

// removeChildren 删除 dir 下的全部内容，但保留 dir 本身（以及 keep 里的子路径）。
// 用于"目录是挂载点"或"目录下还有要保留的备份"的场景；每个子项都单独经过
// HostFS.RemoveAll 的路径守卫。
func removeChildren(ctx context.Context, o *Options, res *Result, dir string, keep ...string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败: %w", dir, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, entry.Name())
		if slices.Contains(keep, path) {
			continue
		}
		if err := o.Deps.Host.RemoveAll(ctx, path); err != nil {
			return fmt.Errorf("删除 %s 失败: %w", path, err)
		}
		res.Deleted = append(res.Deleted, path)
		o.Report.Debugf("已删除 %s", path)
	}
	return nil
}

// stepRuntime 还原主机初始化（运行时二进制默认保留）。
func stepRuntime(ctx context.Context, o *Options, res *Result) error {
	if o.KeepHostInit {
		res.Skipped = append(res.Skipped, "保留主机初始化改动（--keep-hostinit）")
		o.Report.Infof("保留主机初始化改动（--keep-hostinit）")
		return nil
	}
	if o.DryRun {
		o.Report.Infof("将按 %s 还原主机初始化改动", o.Paths.HostInitRecord())
		return nil
	}
	revertErr := o.Deps.HostInit.Revert(ctx, o.Paths)
	if revertErr != nil {
		// 不可自动还原的项必须让运维人员看到，但不改变"文件已删除"的事实。
		res.Warnings = append(res.Warnings, fmt.Sprintf("主机初始化还原不完整：%v", revertErr))
		o.Report.Warnf("主机初始化还原不完整：%v", revertErr)
	} else {
		o.Report.Infof("主机初始化改动已还原")
	}
	if !o.Purge {
		return nil
	}
	// 目录/模块/hook 这类条目按设计不可自动还原：必须继续告警，但不应让
	// 正常安装后的 purge 永远保留备份（CA 私钥、encryption key）。只有真正
	// 的还原失败（尝试了但失败）才会阻断整个根目录删除。
	keepBackup := revertErr != nil
	var incomplete *hostinit.ResetIncompleteError
	if errors.As(revertErr, &incomplete) && !incomplete.HasFailures() {
		keepBackup = false
	}
	if keepBackup {
		// 第 4 步刚写进去的 PKI/加密配置备份是找回数据的唯一途径：还原不完整时
		// 根目录下除 backup/ 之外全部删除，备份连同路径一起留给运维。
		if err := removeChildren(ctx, o, res, o.Paths.Kphase(), o.Paths.Backup()); err != nil {
			return err
		}
		message := fmt.Sprintf("主机初始化还原不完整：已保留备份目录 %s（含本次 PKI 与静态加密配置备份），请人工确认后删除", o.Paths.Backup())
		o.Report.Warnf("%s", message)
		res.Warnings = append(res.Warnings, message)
		return nil
	}
	if err := o.Deps.Host.RemoveAll(ctx, o.Paths.Kphase()); err != nil {
		return fmt.Errorf("删除 %s 失败: %w", o.Paths.Kphase(), err)
	}
	res.Deleted = append(res.Deleted, o.Paths.Kphase())
	o.Report.Infof("已删除 %s", o.Paths.Kphase())
	return nil
}

// deletionList 返回第 4 步要删除的路径。
// 普通 reset 只删 kphase 根目录下的配置入口（node.yaml、cluster.yaml、desired），
// 保留 artifacts/backup/state/hostinit.json；/usr/local/bin 与 /opt/cni/bin 也不删。
// --purge 才把整个 kphase 根目录、运行时配置/数据、托管二进制与 CNI 插件加入清单。
// unit 路径不合法时返回错误：它会拼进 /etc/systemd/system 被 RemoveAll。
func deletionList(o *Options) ([]string, error) {
	list := []string{o.Paths.Kubernetes()}
	if o.Purge {
		list = append(list, o.Paths.Kphase())
	} else {
		// 普通 reset 只清 kphase 配置，保留 artifacts/backup/state/hostinit.json。
		list = append(list, o.Paths.NodeConfig(), o.Paths.ClusterConfig(), o.Paths.Desired())
	}
	if !o.KeepData {
		list = append(list, o.Paths.Kubelet(), o.Paths.EtcdData())
	}
	units := append([]string(nil), ComponentUnits...)
	if o.Purge {
		units = append(units, RuntimeUnitName)
		list = append(list, purgeTargets(o)...)
	}
	for _, unit := range units {
		path, err := unitFilePath(o.Paths, unit)
		if err != nil {
			return nil, err
		}
		list = append(list, path)
	}
	return dedupePaths(list), nil
}

// purgeTargets 是 --purge 额外清理的路径：
// 二进制、CNI 插件、运行时配置/数据、审计日志和 kphase 根目录。
func purgeTargets(o *Options) []string {
	out := []string{
		o.Paths.Kphase(),
		o.Paths.Resolve("/etc/containerd"),
		o.Paths.Resolve("/var/log/kubernetes"),
	}
	// CNI 配置/状态只删 kphase 自管的文件，不能把整个 CNI 目录加入 purge 清单。
	out = append(out, managedCNIPaths(o.Paths, o.CNIPlugin)...)
	if o.ContainerdDataDir != "" {
		out = append(out, o.Paths.Resolve(o.ContainerdDataDir))
	}
	out = append(out, managedBinaryPaths(o)...)
	return out
}

// managedBinaryPaths 返回 BOM 声明的宿主二进制与 CNI 插件的实际路径。
// 只删 BOM 里的名字，不整目录删除 /usr/local/bin 或 /opt/cni/bin，
// 避免误伤同机其他工具/CNI。
func managedBinaryPaths(o *Options) []string {
	b := bom.MustLoad()
	var out []string
	for _, name := range sortedComponentNames(b) {
		comp := b.Components[name]
		for _, binary := range comp.Binaries {
			base := o.Paths.LocalBin()
			if comp.Category == bom.CategoryCNI {
				base = o.Paths.CNIBin()
			}
			p := filepath.Join(base, binary)
			if _, err := os.Lstat(p); err == nil {
				out = append(out, p)
			}
		}
	}
	// kphase 自身不在 BOM 里；如果它安装在 /usr/local/bin，--purge 也一并清掉。
	if exe, err := os.Executable(); err == nil && filepath.Clean(filepath.Dir(exe)) == filepath.Clean(o.Paths.LocalBin()) {
		out = append(out, exe)
	}
	return dedupePaths(out)
}

func sortedComponentNames(b *bom.BOM) []string {
	names := make([]string, 0, len(b.Components))
	for name := range b.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// keptDataPaths 返回 --keep-data 时保留的数据目录。
func keptDataPaths(o *Options) []string {
	if !o.KeepData {
		return nil
	}
	return []string{o.Paths.Kubelet(), o.Paths.EtcdData()}
}
