package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/encryption"
	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `control-plane` phase 的名称。
const PhaseName = "control-plane"

// restartMarkerName 是“控制面文件已写、组件尚未全部重启”的标记名。
const restartMarkerName = "control-plane"

func init() { phase.MustRegister(&Phase{}) }

// installBinaryFunc 安装一个宿主二进制，返回是否有文件被真的替换。
type installBinaryFunc func(ctx context.Context, c *phase.Context, component string) (bool, error)

// Phase 应用本节点的控制面组件。
type Phase struct{}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否运行控制面组件。
func (p *Phase) Applies(c *phase.Context) bool {
	return c.IsMaster()
}

// desiredSpec 渲染本节点的期望状态。
func (p *Phase) desiredSpec(c *phase.Context) (*render.Spec, error) {
	return phase.DesiredSpec(c)
}

// components 按启动顺序返回本节点必须运行的组件。
func (p *Phase) components(c *phase.Context) []controlplane.Component {
	host, ok := c.Self()
	if !ok {
		return nil
	}
	if !host.IsMaster() {
		return nil
	}
	return []controlplane.Component{
		controlplane.ComponentAPIServer,
		controlplane.ComponentControllerManager,
		controlplane.ComponentScheduler,
	}
}

// Check 报告每个组件是否已应用且健康。
// 判据必须同时覆盖“内容”和“运行态”：
//   - 渲染出的 unit 与附属文件（审计策略）必须与磁盘一致；
//   - unit 必须已 enable，组件必须健康；
//   - 上次写文件后如果没完成重启（restart marker），必须重跑。
//
// 只看 unit 存在 + 健康会让额外状态漂移（extraArgs、审计策略、服务被 disable）
// 被静默跳过；这是无守护进程模型下最危险的假阳性。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	runner, err := p.runner(c)
	if err != nil {
		return false, err
	}
	return p.check(ctx, c, runner)
}

func (p *Phase) check(ctx context.Context, c *phase.Context, runner controlplane.Runner) (bool, error) {
	if pending := phase.HasPendingRestart(c, restartMarkerName); pending {
		c.Reporter().Debugf("control plane has a pending certificate/config restart; rerun required")
		return false, nil
	}
	if patchUpgrade(c) {
		c.Reporter().Debugf("release changed (%s -> %s): control plane binaries changed; restart is required to load the new binaries", c.PreviousRelease, c.Release)
		return false, nil
	}
	spec, err := p.desiredSpec(c)
	if err != nil {
		return false, err
	}
	managed := p.managedFiles(c, spec)
	changes := render.ComputeChanges(render.OverlayLive(nil, managed), managed)
	if len(changes) > 0 {
		for _, ch := range changes {
			c.Reporter().Debugf("control plane file needs to be updated: %s (%s)", ch.File.Path, ch.Kind)
		}
		return false, nil
	}
	if !p.kubectlInstalled(c) {
		return false, nil
	}
	if !p.installedBinariesMatch(ctx, c) {
		return false, nil
	}
	// 静态加密配置不在 render.Spec 里（密钥生成是 phase 的职责），必须单独检查：
	// 文件丢失后 apiserver 下次重启会起不来，而 unit/健康检查都还是正常的。
	if c.IsMaster() {
		enc := c.Paths.EncryptionConfig() + "/" + constants.EncryptionConfigName
		if !fsutil.FileExists(enc) {
			c.Reporter().Debugf("encryption config is missing: %s", enc)
			return false, nil
		}
	}
	for _, component := range p.components(c) {
		unit := c.Paths.Resolve("/etc/systemd/system/" + string(component) + ".service")
		if !fsutil.FileExists(unit) {
			return false, nil
		}
		if ec, ok := runner.(interface {
			IsEnabled(context.Context, controlplane.Component) (bool, error)
		}); ok {
			enabled, err := ec.IsEnabled(ctx, component)
			if err != nil {
				return false, err
			}
			if !enabled {
				c.Reporter().Debugf("%s.service is not enabled; rerun required", component)
				return false, nil
			}
		}
		if err := runner.Health(ctx, component); err != nil {
			return false, nil
		}
	}
	return true, nil
}

// installedBinariesMatch 用导入物料里 meta 的逐文件 sha256 检验实际安装的
// 控制面二进制。没有 meta 的手工物料布局无法知道来源摘要，保持旧行为；
// 有 meta（正常 bundle load 的结果）时，同 release 重新打包/二进制被替换
// 也必须让 Check 返回 false，否则 repair 会跳过安装与重启。
func (p *Phase) installedBinariesMatch(ctx context.Context, c *phase.Context) bool {
	meta, err := artifact.LoadMetaOptional(c.Paths.ArtifactDir(c.Release))
	if err != nil {
		c.Reporter().Debugf("failed to read control plane artifact manifest: %v", err)
		return false
	}
	if meta == nil {
		return true
	}
	inst := &kubeletpkg.BinaryInstaller{Paths: c.Paths, Release: c.Release, BOM: c.BOM}
	for _, component := range p.components(c) {
		ok, err := inst.Verify(ctx, string(component))
		if err != nil || !ok {
			c.Reporter().Debugf("control plane binary %s does not match the artifact; reinstall required", component)
			return false
		}
	}
	return true
}

// patchUpgrade 报告本次是否为 release 变化：二进制随 release 变了，unit 可能一字未变。
func patchUpgrade(c *phase.Context) bool {
	return c != nil && c.PreviousRelease != "" && c.PreviousRelease != c.Release
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览每个组件将写入还是重启。
func (p *Phase) DescribeDryRun(_ context.Context, c *phase.Context) ([]string, error) {
	spec, err := p.desiredSpec(c)
	if err != nil {
		return nil, err
	}
	lines := []string{"will install kubectl and control plane binaries (release " + c.Release + ")"}
	for _, ch := range render.ComputeChanges(render.OverlayLive(nil, p.sideFiles(c, spec)), p.sideFiles(c, spec)) {
		lines = append(lines, fmt.Sprintf("will write %s (%04o)", ch.File.Path, ch.File.Mode))
	}
	upgrade := patchUpgrade(c)
	pending := phase.HasPendingRestart(c, restartMarkerName)
	for _, component := range p.components(c) {
		unitPath := c.Paths.Resolve("/etc/systemd/system/" + string(component) + ".service")
		file, ok := spec.Find(unitPath)
		if !ok {
			continue
		}
		why := ""
		switch {
		case unitChanged(unitPath, file.Content):
			why = "unit content changed, restart"
		case upgrade:
			why = "release changed: binaries changed, restart"
		case pending:
			why = "previous restart did not complete, restart"
		default:
			lines = append(lines, fmt.Sprintf("%s already matches desired content; not restarting", component))
			continue
		}
		lines = append(lines, fmt.Sprintf("will apply %s (%s)", component, why))
	}
	if c.IsMaster() {
		lines = append(lines, fmt.Sprintf("will ensure the encryption config exists: %s/%s", c.Paths.EncryptionConfig(), constants.EncryptionConfigName))
	}
	return lines, nil
}

// unitChanged 只读地比较 live unit 与期望内容（含权限），供 dry-run 预览使用。
func unitChanged(unitPath string, content []byte) bool {
	live, err := os.ReadFile(unitPath)
	if err != nil || string(live) != string(content) {
		return true
	}
	info, err := os.Stat(unitPath)
	return err != nil || info.Mode().Perm() != 0o644
}

// Run 按顺序应用本节点的每个组件。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	runner, err := p.runner(c)
	if err != nil {
		return err
	}
	return p.run(ctx, c, runner, p.installBinary)
}

func (p *Phase) run(ctx context.Context, c *phase.Context, runner controlplane.Runner, install installBinaryFunc) error {
	spec, err := p.desiredSpec(c)
	if err != nil {
		return err
	}
	report := c.Reporter()
	// 上一次“写 unit 后重启失败/被杀”留下的标记要在本次写标记之前读出来，
	// 它与 release 变化一起构成“unit 没变也要重启”的理由。
	pendingBefore := phase.HasPendingRestart(c, restartMarkerName)
	forceRestart := pendingBefore || patchUpgrade(c)
	// 先落“待重启”标记，再写任何文件：如果进程在写文件与重启之间被杀，
	// 下一次 Check 必须知道还有组件没加载新配置。
	if err := phase.WriteRestartMarker(c, restartMarkerName, p.componentNames(c),
		"control plane files updated; waiting for components to restart"); err != nil {
		return err
	}
	// 附属文件（审计策略等）必须先于 apiserver 就位：apiserver 启动时立刻读
	// --audit-policy-file，缺文件会直接 crash-loop（真实环境踩过：
	// /etc/kubernetes/audit/policy.yaml 漏写，apiserver 反复 Exited）。
	// 控制面是宿主二进制 + systemd unit：必须先从离线物料安装。真机实测：缺了
	// 这一步，unit 启动即 203/EXEC（找不到 /usr/local/bin/kube-apiserver）。
	// kubectl 是控制面的管理入口：跟控制面二进制一起安装到 /usr/local/bin，
	// 不单独维护命令行工具阶段。
	if _, err := install(ctx, c, constants.ComponentKubectl); err != nil {
		return err
	}
	binaryChanged := map[controlplane.Component]bool{}
	for _, component := range p.components(c) {
		changed, err := install(ctx, c, string(component))
		if err != nil {
			return err
		}
		binaryChanged[component] = changed
	}
	sideRestart, err := p.applySideFiles(c, spec)
	if err != nil {
		return err
	}
	// 静态加密配置必须在 apiserver 启动前存在：密钥只在 master 上生成，
	// 且必须复用已有密钥（重新生成会让已有 Secret 无法解密）。
	if c.IsMaster() {
		path := c.Paths.EncryptionConfig() + "/" + constants.EncryptionConfigName
		if created, err := encryption.EnsureConfig(path, c.IsInitNode); err != nil {
			return err
		} else if created {
			report.Infof("generated encryption config %s (the key is stored only on this host)", path)
		} else {
			report.Debugf("encryption config already exists; reusing the existing key: %s", path)
		}
	}
	for _, component := range p.components(c) {
		unitPath := c.Paths.Resolve("/etc/systemd/system/" + string(component) + ".service")
		file, ok := spec.Find(unitPath)
		if !ok {
			continue
		}
		rs := &controlplane.RenderedSpec{
			Component: component,
			Unit:      file.Content,
			Restart: forceRestart || binaryChanged[component] ||
				(component == controlplane.ComponentAPIServer && sideRestart),
		}
		if err := runner.Apply(ctx, rs); err != nil {
			return fmt.Errorf("failed to apply %s: %w", component, err)
		}
		report.Infof("%s is in effect", component)
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	return nil
}

// installBinary 安装一个宿主二进制，报告是否有文件被真的替换。
func (p *Phase) installBinary(ctx context.Context, c *phase.Context, component string) (bool, error) {
	changed, err := kubeletpkg.InstallComponentChanged(ctx, c.Paths, c.Release, c.BOM,
		func(format string, args ...any) { c.Reporter().Infof(format, args...) }, component)
	if err != nil {
		return false, fmt.Errorf("failed to install %s binary: %w", component, err)
	}
	return changed, nil
}

// componentNames 返回本节点控制面组件名，用于 restart marker。
func (p *Phase) componentNames(c *phase.Context) []string {
	components := p.components(c)
	out := make([]string, 0, len(components))
	for _, component := range components {
		out = append(out, string(component))
	}
	return out
}

// kubectlInstalled 报告控制面的 kubectl 是否已经安装到 /usr/local/bin。
// 只看真实文件，不依赖物料（Check 可能在物料还没拉取的规划阶段运行）。
func (p *Phase) kubectlInstalled(c *phase.Context) bool {
	host, ok := c.Self()
	if !ok || !host.IsMaster() {
		return true
	}
	if c.BOM == nil || c.BOM.ComponentVersion(constants.ComponentKubectl) == "" {
		return false
	}
	target := c.Paths.Resolve(filepath.Join(constants.DefaultLocalBinDir, constants.ComponentKubectl))
	info, err := os.Lstat(target)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// managedFiles 返回本节点控制面组件拥有的全部受管文件（unit + 审计策略等）。
// Check 用它做内容/权限比较：unit 由 controlplane.Runner 应用，附属文件由
// 本 phase 自己写；两者漏掉任何一个都会让配置漂移被静默跳过。
func (p *Phase) managedFiles(c *phase.Context, spec *render.Spec) *render.Spec {
	out := &render.Spec{
		Node:      spec.Node,
		ClusterID: spec.ClusterID,
		Release:   spec.Release,
	}
	for _, component := range p.components(c) {
		for _, f := range spec.FilesOf(string(component)) {
			if f.Kind == render.KindManifest {
				continue
			}
			out.Add(f)
		}
	}
	out.Sort()
	return out
}

// sideFiles 返回 unit 之外的附属文件（目前是审计策略）。
// unit 由 controlplane.Runner 负责（原子替换 + 健康等待 + 回滚），这里不再
// 重复写一遍；否则 Run 会在 daemon-reload 之前先落一次 unit，语义重复。
func (p *Phase) sideFiles(c *phase.Context, spec *render.Spec) *render.Spec {
	out := &render.Spec{
		Node:      spec.Node,
		ClusterID: spec.ClusterID,
		Release:   spec.Release,
	}
	for _, component := range p.components(c) {
		for _, f := range spec.FilesOf(string(component)) {
			if f.Kind == render.KindManifest || f.Kind == render.KindUnit {
				continue
			}
			out.Add(f)
		}
	}
	out.Sort()
	return out
}

// applySideFiles 幂等地写出附属文件：内容与磁盘一致时不重写（避免无谓的重启）。
// 返回 true 表示 kube-apiserver 的附属文件（当前是审计策略）发生了变化，必须
// 重启 apiserver 才会加载新内容——它只在启动时读取 --audit-policy-file。
func (p *Phase) applySideFiles(c *phase.Context, spec *render.Spec) (bool, error) {
	side := p.sideFiles(c, spec)
	if len(side.Files) == 0 {
		return false, nil
	}
	changes := render.ComputeChanges(render.OverlayLive(nil, side), side)
	if len(changes) == 0 {
		return false, nil
	}
	report := c.Reporter()
	// render.ApplyChanges 已经为每个落盘文件打印“已写入 …”，这里不再重复。
	if _, err := render.ApplyChanges(changes, c.Paths, c.Clock(), report); err != nil {
		return false, fmt.Errorf("failed to write control plane side files: %w", err)
	}
	actions := render.PendingActions(changes)
	action := actions[constants.ComponentAPIServer]
	return action == render.ActionRestart || action == render.ActionRecreate, nil
}

// runner 返回 systemd runner（与 certs phase 共用 controlplane.NewSystemdRunner）。
func (p *Phase) runner(c *phase.Context) (controlplane.Runner, error) {
	port := 0
	if c.Cluster != nil {
		port = c.Cluster.APIServerPort()
	}
	return controlplane.NewSystemdRunner(controlplane.SystemdRunnerOptions{
		Paths:         c.Paths,
		APIServerPort: port,
		Report:        func(format string, args ...any) { c.Reporter().Debugf(format, args...) },
	})
}
