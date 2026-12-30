package controlplanevip

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/execx"
	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `control-plane-vip` phase 的名称。
const PhaseName = "control-plane-vip"

// DefaultVIPReadyTimeout 是等待 VIP 可访问 API 的上限。kube-vip 需要先完成
// leader election，正常情况下数秒内可用；首次启动/证书轮换后给足余量。
const DefaultVIPReadyTimeout = 2 * time.Minute

// kubeVIPUnit 是 kube-vip.service 的 unit 名。
const kubeVIPUnit = constants.ComponentKubeVIP + ".service"

// restartMarkerName 是“配置/二进制已写、尚未确认服务重启并拿到 VIP”的标记名。
const restartMarkerName = PhaseName

func init() { phase.MustRegister(&Phase{}) }

// serviceManager 是本 phase 对 systemd 的最小依赖；UnitController 实现它。
// 单独定义窄接口便于测试注入，也避免把 Disable/DaemonReload 加进 kubelet 等
// 其他 phase 使用的 systemd.ServiceManager。
type serviceManager interface {
	Enable(ctx context.Context, unit string) error
	Restart(ctx context.Context, unit string) error
	Stop(ctx context.Context, unit string) error
	Disable(ctx context.Context, unit string) error
	IsActive(ctx context.Context, unit string) (bool, error)
	IsEnabled(ctx context.Context, unit string) (bool, error)
	DaemonReload(ctx context.Context) error
}

// binaryInstaller 是本 phase 对离线物料安装器的最小依赖。
type binaryInstaller interface {
	Install(ctx context.Context, component string) (dir string, changed bool, err error)
	Verify(ctx context.Context, component string) (bool, error)
}

// Phase 在每台 master 上安装/启动/清理 kube-vip。
type Phase struct {
	// ServiceManager 控制 kube-vip.service；为 nil 时构造 systemd 实现。
	ServiceManager serviceManager
	// Health 探测 VIP 上的 apiserver /readyz，用于等待和 Check。
	Health controlplane.HealthChecker
	// Installer 安装 kube-vip 二进制；为 nil 时使用离线物料安装器。
	Installer binaryInstaller
	// WaitKnobs 注入等待 VIP 的超时/间隔/睡眠。
	phase.WaitKnobs
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本 phase 是否适用于本节点：所有 master 都需要它，以便在
// controlPlane.kubeVip 被关闭时清理遗留的 kube-vip 文件/service。默认关闭时
// 它只是幂等的空操作。
func (p *Phase) Applies(c *phase.Context) bool {
	return c != nil && c.IsMaster()
}

func enabled(c *phase.Context) bool {
	return c != nil && c.Cluster != nil && c.Cluster.ControlPlane.KubeVIPEnabled()
}

func (p *Phase) desiredFiles(c *phase.Context) (*render.Spec, error) {
	spec, err := phase.DesiredSpec(c)
	if err != nil {
		return nil, err
	}
	spec = render.SelectComponent(spec, constants.ComponentKubeVIP)
	if len(spec.Files) == 0 {
		return nil, fmt.Errorf("kube-vip is enabled but no kube-vip files were rendered: check the master role and controlPlane.kubeVip configuration")
	}
	return spec, nil
}

func unitPath(c *phase.Context) string {
	return c.Paths.Resolve("/etc/systemd/system/" + kubeVIPUnit)
}

// managedPaths 是本 phase 拥有的全部文件，包括由 kubeconfig phase 写入的专用
// kubeconfig 与客户端证书。关闭 provider 时它们都要清理，避免留下一份仍被
// RBAC 授权的旧凭据。
func (p *Phase) managedPaths(c *phase.Context) []string {
	return []string{
		c.Paths.Resolve(constants.KubeVIPConfigPath),
		unitPath(c),
		c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName),
		c.Paths.CertPath(constants.KubeVIPClientCertName),
		c.Paths.CertPath(constants.KubeVIPClientKeyName),
	}
}

func (p *Phase) hasManagedFiles(c *phase.Context) bool {
	for _, path := range p.managedPaths(c) {
		if fsutil.FileExists(path) {
			return true
		}
	}
	return false
}

// Check 报告 kube-vip 是否已经应用并生效。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	if phase.HasPendingRestart(c, restartMarkerName) {
		c.Reporter().Debugf("kube-vip has an unfinished restart; rerun the phase")
		return false, nil
	}
	if !enabled(c) {
		return p.checkDisabled(ctx, c)
	}
	spec, err := p.desiredFiles(c)
	if err != nil {
		return false, err
	}
	drift, err := render.Drift(spec)
	if err != nil {
		return false, err
	}
	if len(drift) > 0 {
		return false, nil
	}
	if _, err := os.Stat(unitPath(c)); err != nil {
		return false, nil
	}
	sm := p.serviceManager(c)
	enabledNow, err := sm.IsEnabled(ctx, kubeVIPUnit)
	if err != nil {
		return false, err
	}
	if !enabledNow {
		return false, nil
	}
	active, err := sm.IsActive(ctx, kubeVIPUnit)
	if err != nil {
		return false, err
	}
	if !active {
		return false, nil
	}
	inst := p.installer(c)
	ok, err := inst.Verify(ctx, constants.ComponentKubeVIP)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if _, err := os.Stat(c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)); err != nil {
		c.Reporter().Debugf("kube-vip kubeconfig is missing: %v", err)
		return false, nil
	}
	for _, path := range []string{
		c.Paths.CertPath(constants.KubeVIPClientCertName),
		c.Paths.CertPath(constants.KubeVIPClientKeyName),
	} {
		if _, err := os.Stat(path); err != nil {
			c.Reporter().Debugf("kube-vip client credential is missing: %v", err)
			return false, nil
		}
	}
	if err := p.checkVIP(ctx, c); err != nil {
		c.Reporter().Debugf("kube-vip VIP is not ready: %v", err)
		return false, nil
	}
	return true, nil
}

// checkDisabled 判断关闭 provider 后是否已经清理干净。只要仍留有受管文件，
// 或 service 仍处于 active/enabled，就返回 false 让 Run 做清理。
func (p *Phase) checkDisabled(ctx context.Context, c *phase.Context) (bool, error) {
	if p.hasManagedFiles(c) {
		return false, nil
	}
	sm := p.serviceManager(c)
	active, err := sm.IsActive(ctx, kubeVIPUnit)
	if err != nil {
		return false, err
	}
	if active {
		return false, nil
	}
	isEnabled, err := sm.IsEnabled(ctx, kubeVIPUnit)
	if err != nil {
		return false, err
	}
	if isEnabled {
		return false, nil
	}
	return true, nil
}

// DescribeDryRun 只读预览将要写入/删除/重启的内容。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	if !enabled(c) {
		var lines []string
		for _, path := range p.managedPaths(c) {
			if fsutil.FileExists(path) {
				lines = append(lines, "will delete "+path)
			}
		}
		if len(lines) == 0 {
			return []string{"kube-vip is not configured and no managed files remain"}, nil
		}
		return append(lines, "will stop and disable "+kubeVIPUnit+" if it is running"), nil
	}
	spec, err := p.desiredFiles(c)
	if err != nil {
		return nil, err
	}
	lines := []string{fmt.Sprintf("will install kube-vip binary (release %s) to %s", c.Release, c.Paths.LocalBin())}
	changes := render.ComputeChanges(render.OverlayLive(nil, spec), spec)
	if len(changes) == 0 {
		lines = append(lines, "kube-vip files match the desired state; nothing to write")
	}
	for _, ch := range changes {
		lines = append(lines, fmt.Sprintf("will write %s (%04o)", ch.File.Path, ch.File.Mode))
	}
	if active, err := p.serviceManager(c).IsActive(ctx, kubeVIPUnit); err != nil || !active {
		lines = append(lines, "will enable and start "+kubeVIPUnit)
	} else if len(changes) > 0 || phase.HasPendingRestart(c, restartMarkerName) ||
		phase.ReleaseChanged(c) || p.checkVIP(ctx, c) != nil {
		lines = append(lines, "will restart "+kubeVIPUnit+" to load changed files or restore VIP health")
	} else {
		lines = append(lines, kubeVIPUnit+" is already running with unchanged files; not restarting")
	}
	lines = append(lines, fmt.Sprintf("will wait for the VIP %s to serve /readyz", vipHealthCheck(c).URL()))
	return lines, nil
}

// Run 安装二进制、写配置与 unit、重启 service，并等待 VIP 可访问 API。
// 关闭 kube-vip 时只清理它自己拥有的配置、service 与凭据。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	if !enabled(c) {
		return p.remove(ctx, c)
	}
	spec, err := p.desiredFiles(c)
	if err != nil {
		return err
	}
	kubeconfigPath := c.Paths.KubeconfigPath(constants.KubeVIPKubeconfigName)
	if !fsutil.FileExists(kubeconfigPath) {
		return fmt.Errorf("missing %s: run the kubeconfig phase (and certs phase on a new master) before starting kube-vip", kubeconfigPath)
	}
	certPath := c.Paths.CertPath(constants.KubeVIPClientCertName)
	if !fsutil.FileExists(certPath) {
		return fmt.Errorf("missing %s: run the kubeconfig phase before starting kube-vip", certPath)
	}
	keyPath := c.Paths.CertPath(constants.KubeVIPClientKeyName)
	if !fsutil.FileExists(keyPath) {
		return fmt.Errorf("missing %s: run the kubeconfig phase before starting kube-vip", keyPath)
	}
	report := c.Reporter()
	inst := p.installer(c)
	dir, binaryChanged, err := inst.Install(ctx, constants.ComponentKubeVIP)
	if err != nil {
		return fmt.Errorf("failed to install kube-vip binary: %w", err)
	}
	if binaryChanged {
		report.Infof("kube-vip binary installed: %s", dir)
	} else {
		report.Infof("kube-vip binary already matches the desired content: %s", dir)
	}
	sm := p.serviceManager(c)
	changes := render.ComputeChanges(render.OverlayLive(nil, spec), spec)
	pending := phase.HasPendingRestart(c, restartMarkerName)
	active, activeErr := sm.IsActive(ctx, kubeVIPUnit)
	vipUnhealthy := false
	if activeErr == nil && active {
		if err := p.checkVIP(ctx, c); err != nil {
			vipUnhealthy = true
			report.Debugf("VIP health check failed (%v); kube-vip will be restarted", err)
		}
	}
	restartNeeded := len(changes) > 0 || binaryChanged || pending || activeErr != nil || !active ||
		phase.ReleaseChanged(c) || vipUnhealthy
	if restartNeeded {
		if err := phase.WriteRestartMarker(c, restartMarkerName, []string{kubeVIPUnit},
			"kube-vip files or binary updated; waiting for restart and VIP readiness"); err != nil {
			return err
		}
	}
	if len(changes) == 0 {
		report.Infof("kube-vip files match the desired state; no changes needed")
	} else if _, err := render.ApplyChanges(changes, c.Paths, c.Clock(), report); err != nil {
		return fmt.Errorf("failed to apply kube-vip files: %w", err)
	}
	if err := sm.Enable(ctx, kubeVIPUnit); err != nil {
		return err
	}
	if restartNeeded {
		if err := sm.Restart(ctx, kubeVIPUnit); err != nil {
			return err
		}
		report.Infof("%s started or restarted", kubeVIPUnit)
	}
	if err := p.waitVIP(ctx, c); err != nil {
		return fmt.Errorf("kube-vip did not make the VIP ready: %w", err)
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	report.Infof("kube-vip is in effect; VIP %s is serving the API", vipHealthCheck(c).Address)
	return nil
}

// remove 在 provider 关闭时停止/禁用 service 并移除 kube-vip 的配置与凭据。
func (p *Phase) remove(ctx context.Context, c *phase.Context) error {
	report := c.Reporter()
	sm := p.serviceManager(c)
	// 查询失败时按"仍在运行"处理：不能因为一次 systemd 查询失败就跳过
	// 停止/禁用，让已关闭的 kube-vip 继续持有 VIP。
	active, activeErr := sm.IsActive(ctx, kubeVIPUnit)
	if activeErr != nil {
		active = true
	}
	if !p.hasManagedFiles(c) && !active {
		if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
			return err
		}
		report.Infof("controlPlane.kubeVip is not enabled and no kube-vip files remain")
		return nil
	}
	if err := sm.Stop(ctx, kubeVIPUnit); err != nil {
		return err
	}
	if err := sm.Disable(ctx, kubeVIPUnit); err != nil {
		return err
	}
	old := &render.Spec{Node: c.NodeName()}
	if prev := c.PreviousSpec(); prev != nil {
		old = render.SelectComponent(prev, constants.ComponentKubeVIP)
	}
	for _, path := range p.managedPaths(c) {
		if !fsutil.FileExists(path) {
			continue
		}
		if _, ok := old.Find(path); !ok {
			old.Files = append(old.Files, render.File{
				Path: path, Component: constants.ComponentKubeVIP, Kind: render.KindOther,
			})
		}
	}
	changes := render.ComputeChanges(old, &render.Spec{Node: c.NodeName()})
	if len(changes) > 0 {
		if _, err := render.ApplyChanges(changes, c.Paths, c.Clock(), report); err != nil {
			return fmt.Errorf("failed to remove kube-vip files: %w", err)
		}
		report.Infof("removed %d kube-vip files", len(changes))
	}
	if err := sm.DaemonReload(ctx); err != nil {
		return err
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	report.Infof("kube-vip is disabled: service stopped/disabled and managed files removed")
	return nil
}

// waitVIP 等待 VIP 上的 apiserver /readyz 可达。kube-vip 自己读取本机
// kubeconfig，VIP 起来前 APIServer 已经可用；这里的等待只影响本 phase 的收敛判定。
func (p *Phase) waitVIP(ctx context.Context, c *phase.Context) error {
	opts := p.PollOptions(c, DefaultVIPReadyTimeout, 2*time.Second)
	return phase.Poll(ctx, opts, func() (bool, error) {
		err := p.health().Check(ctx, vipHealthCheck(c))
		return err == nil, err
	})
}

func (p *Phase) checkVIP(ctx context.Context, c *phase.Context) error {
	return p.health().Check(ctx, vipHealthCheck(c))
}

func vipHealthCheck(c *phase.Context) controlplane.HealthCheck {
	address := "127.0.0.1:" + fmt.Sprint(constants.APIServerPort)
	if c != nil && c.Cluster != nil {
		address = fmt.Sprintf("%s:%d", vipAddress(c), c.Cluster.APIServerPort())
	}
	return controlplane.HealthCheck{Scheme: "https", Address: address, Path: "/readyz"}
}

func vipAddress(c *phase.Context) string {
	if c == nil || c.Cluster == nil {
		return "127.0.0.1"
	}
	if address, ok := c.Cluster.KubeVIPAddress(); ok {
		return address
	}
	return "127.0.0.1"
}

func (p *Phase) installer(c *phase.Context) binaryInstaller {
	if p.Installer != nil {
		return p.Installer
	}
	return &kubeletpkg.BinaryInstaller{
		Paths:       c.Paths,
		MaterialKey: c.Material(),
		BOM:         c.BOM,
		Report:      func(format string, args ...any) { c.Reporter().Debugf(format, args...) },
	}
}

func (p *Phase) serviceManager(c *phase.Context) serviceManager {
	if p.ServiceManager != nil {
		return p.ServiceManager
	}
	return systemd.UnitController{Runner: execx.Default(), Report: c.Reporter(), Timeout: 30 * time.Second}
}

func (p *Phase) health() controlplane.HealthChecker {
	if p.Health != nil {
		return p.Health
	}
	return controlplane.NewHTTPChecker()
}
