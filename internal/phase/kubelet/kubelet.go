package kubelet

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/kubeconfig"
	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/loadbalancer"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `kubelet` phase 的名称。
const PhaseName = "kubelet"

// restartMarkerName 是“kubelet 文件已写、尚未成功重启”的标记名。
const restartMarkerName = "kubelet"

// DefaultLocalProxyReadyTimeout 是切换 kubelet 到本地代理前等待 haproxy 就绪的上限。
// haproxy 是 kubelet 管理的静态 Pod：kubelet 尚未切到本地代理时仍能直连 master
// 启动它；但切过去之后若 haproxy 没起来，kubelet 就再也连不上 apiserver。
const DefaultLocalProxyReadyTimeout = 2 * time.Minute

// DefaultServingCSRTimeout 是等待 kubelet serving CSR 审批/签发的上限。
// kubelet 启动后异步发起 CSR，apiserver 批准后由 kube-controller-manager 签发、
// kubelet 落盘；master 上还要等 Node 对象注册后才能核对 SAN，所以需要有界等待。
const DefaultServingCSRTimeout = 60 * time.Second

func init() { phase.MustRegister(&Phase{}) }

// patchUpgrade 报告本次是否为 release 变化：二进制随 release 变了，配置可能一字未变。
func patchUpgrade(c *phase.Context) bool {
	return c != nil && c.PreviousRelease != "" && c.PreviousRelease != c.Release
}

// Phase 安装并启动本节点的 kubelet。
type Phase struct {
	// ServiceManager 控制 kubelet.service；为 nil 时构造 systemd 实现。
	ServiceManager systemd.ServiceManager
	// NodeClient 上报 Node 就绪状态；为 nil 时用节点的 kubeconfig 构造 client-go
	// 实现。
	NodeClient kubeletpkg.NodeClient
	// Installer 安装 kubelet 二进制；为 nil 时使用默认安装器。
	Installer *kubeletpkg.BinaryInstaller
	// WaitKnobs 统一等待循环的超时/间隔/睡眠/时钟注入（见 phase.WaitKnobs）。
	phase.WaitKnobs
	// Health 探测 kubelet 健康端点，用于诊断。
	Health controlplane.HealthChecker

	mu      sync.Mutex
	applied []render.AppliedChange

	// servingAcknowledged 表示本次 Run 已经在 worker 上说明过
	// “serving CSR 等 master 审批”：审批是 master 的外部动作，worker 本地
	// 配置已经完成，post-check 不应再把它算成未收敛。
	servingAcknowledged bool
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 表示本节点是否运行 kubelet：worker（含 master+worker）才运行；
// 纯控制面 master 不装 kubelet，也不注册 Node。
func (p *Phase) Applies(c *phase.Context) bool {
	host, ok := c.Self()
	return ok && host.IsWorker()
}

// desiredSpec 渲染本节点的期望状态。
func (p *Phase) desiredSpec(c *phase.Context) (*render.Spec, error) {
	if c.Cluster == nil || c.Host == nil {
		return nil, fmt.Errorf("cannot render desired kubelet state: cluster configuration or node identity is missing")
	}
	return phase.DesiredSpec(c)
}

// Check 表示 kubelet 是否已安装、运行并完成注册。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	if pending := phase.HasPendingRestart(c, restartMarkerName); pending {
		c.Reporter().Debugf("kubelet has an unfinished restart; rerun the phase")
		return false, nil
	}
	if patchUpgrade(c) {
		c.Reporter().Debugf("release changed (%s -> %s): kubelet binary changed; restart to load the new binary", c.PreviousRelease, c.Release)
		return false, nil
	}
	spec, err := p.desiredSpec(c)
	if err != nil {
		return false, err
	}
	if len(kubeletpkg.DesiredFiles(spec)) == 0 {
		return false, fmt.Errorf("rendered spec has no kubelet files: check that the kubelet builder in internal/render applies to this node")
	}
	if _, ok := c.Self(); !ok {
		return false, fmt.Errorf("cannot resolve this host in the cluster configuration; kubelet requires a node identity")
	}
	installer := p.installer(c)
	sm := p.serviceManager(c)
	nc, err := p.nodeClient(c)
	if err != nil {
		if host, ok := c.Self(); ok && host.IsMaster() {
			// master 的 admin.conf 由 kubeconfig phase 直签，缺失/损坏是顺序或配置
			// 错误，不能被当成“还没完成”静默跳过。
			return false, err
		}
		// worker 在 TLS Bootstrap 完成前没有可用的 kubeconfig，这属于“还没完成”。
		c.Reporter().Debugf("Kubernetes client not available yet (%v); treating as incomplete", err)
		return false, nil
	}
	done, err := kubeletpkg.Check(ctx, kubeletpkg.CheckOptions{
		Paths:          c.Paths,
		Spec:           spec,
		Node:           c.NodeName(),
		Installer:      installer,
		ServiceManager: sm,
		NodeClient:     nc,
		Report:         func(format string, args ...any) { c.Reporter().Debugf(format, args...) },
	})
	if err != nil {
		return false, err
	}
	if done {
		if p.needLocalProxySwitch(c) {
			c.Reporter().Debugf("kubelet is still using the bootstrap endpoint and has not switched to the local proxy; the next repair will retry")
			return false, nil
		}
		if p.needControlPlaneSwitch(c) {
			c.Reporter().Debugf("kubelet still points to the old control plane endpoint; the next repair will retry")
			return false, nil
		}
		converged, err := p.servingTLSConverged(ctx, c)
		if err != nil {
			return false, err
		}
		if !converged {
			return false, nil
		}
	}
	return done, nil
}

// servingTLSConverged 报告 kubelet serving TLS 是否已收敛（见 internal/kubelet/servingcsr.go）：
// 本机 serving 证书已由集群 CA 签发；master 上还要求集群里没有积压的待审批 serving CSR
// ——master 是唯一持有 admin 凭据、能做审批的位置，worker 的 CSR 只能等它。
// 未启用 serverTLSBootstrap 时视为已收敛（kubelet 会一直用自签证书，apiserver 侧
// 也未开启校验）。
func (p *Phase) servingTLSConverged(ctx context.Context, c *phase.Context) (bool, error) {
	enabled, err := kubeletpkg.ServerTLSBootstrapEnabled(c.Paths)
	if err != nil || !enabled {
		return true, nil
	}
	host, ok := c.Self()
	master := ok && host.IsMaster()
	if !kubeletpkg.ServingCertIssuedByCA(c.Paths) {
		// worker 不能审批自己的 serving CSR（没有 approval 权限）。Run 已经
		// 明确告警并指向 master；这里把 worker 的本地配置视为完成，避免
		// 每次 join/repair 都以“kubelet 未收敛”收尾。
		if !master && p.servingAcknowledged {
			return true, nil
		}
		c.Reporter().Debugf("kubelet serving certificate has not been issued by the cluster CA yet (serving CSR pending approval); rerun the phase")
		return false, nil
	}
	if !master {
		return true, nil
	}
	nc, err := p.nodeClient(c)
	if err != nil {
		return false, err
	}
	n, err := nc.PendingServingCSRs(ctx)
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			c.Reporter().Debugf("current credentials cannot count serving CSRs (%v); skipping cluster-wide check", err)
			return true, nil
		}
		return false, err
	}
	if n > 0 {
		c.Reporter().Debugf("cluster has %d kubelet serving CSRs awaiting approval; rerun the phase to approve them", n)
		return false, nil
	}
	return true, nil
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览将要安装/写入/重启什么。
func (p *Phase) DescribeDryRun(_ context.Context, c *phase.Context) ([]string, error) {
	spec, err := p.desiredSpec(c)
	if err != nil {
		return nil, err
	}
	changes := p.changes(c, kubeletSpec(spec))
	lines := []string{fmt.Sprintf("will install kubelet binary (release %s) to %s", c.Release, kubeletpkg.BinaryInstallPath)}
	if len(changes) == 0 {
		lines = append(lines, "kubelet files match the desired state; nothing to write")
	}
	for _, ch := range changes {
		lines = append(lines, fmt.Sprintf("will write %s (%04o, %s)", ch.File.Path, ch.File.Mode, ch.File.OnChange))
	}
	switch {
	case len(changes) > 0 || phase.HasPendingRestart(c, restartMarkerName):
		lines = append(lines, fmt.Sprintf("will restart %s (file changes or previous restart incomplete)", kubeletpkg.UnitName))
	case patchUpgrade(c):
		lines = append(lines, fmt.Sprintf("will restart %s (release changed: binary changed)", kubeletpkg.UnitName))
	default:
		lines = append(lines, fmt.Sprintf("%s is already running with unchanged files; not restarting", kubeletpkg.UnitName))
	}
	if p.needLocalProxySwitch(c) {
		lines = append(lines, "will point kubelet.conf at the local proxy "+phase.LocalAPIEndpoint(c)+" and restart kubelet")
	}
	if p.needControlPlaneSwitch(c) {
		lines = append(lines, "will point kubelet.conf at the new control plane endpoint "+controlPlaneEndpoint(c)+" and restart kubelet")
	}
	lines = append(lines, "will wait for kubelet to be ready and approve kubelet serving CSRs (requires admin credentials)")
	return lines, nil
}

// Run 安装二进制、应用期望文件、（重新）启动 unit，并等到节点 Ready。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	report := c.Reporter()
	p.servingAcknowledged = false
	spec, err := p.desiredSpec(c)
	if err != nil {
		return err
	}
	if len(kubeletpkg.DesiredFiles(spec)) == 0 {
		return fmt.Errorf("rendered spec has no kubelet files: check that the kubelet builder in internal/render applies to this node")
	}
	host, ok := c.Self()
	if !ok {
		return fmt.Errorf("cannot resolve this host in the cluster configuration; kubelet requires a node identity")
	}
	installer := p.installer(c)
	sm := p.serviceManager(c)

	// 1. 二进制：kubelet 由 systemd 运行，必须安装。binaryChanged 表示运行中的
	// kubelet 还在用旧文件，即使配置一字未变也必须重启。
	dir, binaryChanged, err := installer.Install(ctx, constants.ComponentKubelet)
	if err != nil {
		return err
	}
	if binaryChanged {
		report.Infof("kubelet binary installed: %s", dir)
	} else {
		report.Infof("kubelet binary already matches the desired content: %s", dir)
	}

	// 2. 期望文件：只写本 phase 拥有的 kubelet 文件，改动前先备份。
	// 其他组件（containerd、控制面……）的文件由各自的 phase 负责。
	kSpec := kubeletSpec(spec)
	changes := p.changes(c, kSpec)
	pendingRestart := phase.HasPendingRestart(c, restartMarkerName)
	// 重启判据：文件变化、二进制变化（release 变化）、上一次写文件后没完成重启。
	restartNeeded := len(changes) > 0 || binaryChanged || pendingRestart || patchUpgrade(c)
	if restartNeeded {
		// 先落标记再写文件：kubelet 只在启动时读 kubeconfig/unit，
		// 写完未重启的窗口必须让下一次 Check 看见。
		if err := phase.WriteRestartMarker(c, restartMarkerName, []string{kubeletpkg.UnitName},
			"kubelet files or binary updated; waiting for kubelet restart"); err != nil {
			return err
		}
	}
	if len(changes) == 0 {
		report.Infof("kubelet files match the desired state; no changes needed")
	} else {
		applied, err := render.ApplyChanges(changes, c.Paths, c.Clock(), report)
		p.remember(applied)
		if err != nil {
			rbErr := p.rollbackFiles(c, sm)
			if rbErr != nil {
				return fmt.Errorf("failed to write kubelet files: %w; rollback also failed: %v", err, rbErr)
			}
			return fmt.Errorf("failed to write kubelet files (rolled back): %w", err)
		}
	}

	// 3. 启用并按需启动/重启 unit。
	if err := p.ensureService(ctx, c, sm, spec, restartNeeded); err != nil {
		return err
	}

	// worker 的 kubelet.conf 在 TLS Bootstrap 完成前不存在，NodeClient 工厂第一次
	// 可能失败；一旦构造成功就缓存，等待循环不再每 2 秒新建一个 clientset。
	clientFn := p.clientOnce(c)

	// 3.4 worker 的 kubelet.conf 若仍指向旧入口（本地代理端口变化，或上次切换
	// 失败），必须在等待 Ready 之前改指并重启：kubelet 连不上 apiserver 时 Node
	// 永远不 Ready，第 5 步的切换就没有机会执行。新加入节点此时还没有
	// kubelet.conf，仍由第 5 步在 TLS Bootstrap 完成后处理。
	if _, err := p.switchToLocalProxyIfReady(ctx, c, sm); err != nil {
		return err
	}

	// 3.5 externalEndpoints 模式下 worker 直连外部入口，没有本地代理兜底：
	// kubelet.conf 由 TLS Bootstrap 写出、不归 kubeconfig phase 管理，改 LB 的
	// IP/端口后不会自己更新。必须先改指新入口再重启，否则后面的 Ready 等待
	// 会一直连旧地址（旧 IP 失效时 repair 永远等不到）。
	if p.needControlPlaneSwitch(c) {
		if p.switchKubeletToControlPlaneEndpoint(c) {
			if err := sm.Restart(ctx, kubeletpkg.UnitName); err != nil {
				return fmt.Errorf("failed to restart kubelet after switching to the control plane endpoint: %w", err)
			}
			c.Reporter().Infof("kubelet restarted to use the new control plane endpoint")
		}
	}

	// 4. 等待就绪：master 只等本机 healthz，worker 等 TLS Bootstrap 与注册。
	if err := p.wait(ctx, c, c.NodeName(), host.IsMaster(), clientFn); err != nil {
		return err
	}

	// 5. worker 的 kubelet 在引导阶段必须直连 master（本地代理还没起来），
	// 就绪后应改走 127.0.0.1:<apiServerPort>（本地代理），否则 master 故障时
	// worker 失去 HA 能力。新加入节点在这一步才拿到 kubelet.conf，所以切换
	// 仍保留在这里；已安装节点的漂移已由 3.4 提前收敛。
	// kubelet 只在启动时读 kubeconfig 的 server，改文件后必须重启才生效
	// （真机实测：只改文件时 kubelet 仍连 10.8.2.101，m1 故障后 w1 NotReady）。
	if switched, err := p.switchToLocalProxyIfReady(ctx, c, sm); err != nil {
		return err
	} else if switched {
		if err := p.wait(ctx, c, c.NodeName(), host.IsMaster(), clientFn); err != nil {
			return fmt.Errorf("failed to wait for kubelet readiness after switching to the local proxy: %w", err)
		}
	}

	// 6. worker 完成 TLS Bootstrap 后 bootstrap-kubelet.conf 不再需要；
	// 它含明文 join token，2h 有效期内落到备份/镜像里就是可用凭证。
	if err := p.cleanupBootstrapKubeconfig(c); err != nil {
		report.Warnf("failed to clean up bootstrap-kubelet.conf: %v", err)
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}

	// 7. serving TLS：审批 kubelet serving CSR（master 用 admin 凭据，连同集群里
	// 其它节点积压的 CSR），等本机 serving 证书由集群 CA 签发。
	p.reconcileServingCSRs(ctx, c, clientFn)
	return nil
}

// clientOnce 返回惰性、只构造一次的 NodeClient 工厂：worker 的 kubelet.conf 在
// TLS Bootstrap 完成后才出现，第一次可能失败；一旦成功就缓存，等待循环不再
// 每轮重新读 kubeconfig、新建 clientset。
func (p *Phase) clientOnce(c *phase.Context) kubeletpkg.NodeClientFactory {
	var (
		mu sync.Mutex
		nc kubeletpkg.NodeClient
	)
	return func(context.Context) (kubeletpkg.NodeClient, error) {
		mu.Lock()
		defer mu.Unlock()
		if nc != nil {
			return nc, nil
		}
		client, err := p.nodeClient(c)
		if err != nil {
			return nil, err
		}
		nc = client
		return nc, nil
	}
}

// cleanupBootstrapKubeconfig 删除 worker 的引导 kubeconfig。
// 只在 kubelet.conf 已经以 system:node:<节点名> 身份存在时删除；否则保留，
// 让下一次 repair 还能继续 TLS Bootstrap。
func (p *Phase) cleanupBootstrapKubeconfig(c *phase.Context) error {
	host, ok := c.Self()
	if !ok || host.IsMaster() {
		return nil
	}
	bootstrap := c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
	if !fsutil.FileExists(bootstrap) {
		return nil
	}
	kubeletConf := c.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	cfg, err := clientcmd.LoadFromFile(kubeletConf)
	if err != nil {
		return nil
	}
	identity, err := kubeconfig.ClientIdentity(cfg, kubeletConf)
	if err != nil || identity != "system:node:"+c.NodeName() {
		return nil
	}
	if err := os.Remove(bootstrap); err != nil && !os.IsNotExist(err) {
		return err
	}
	c.Reporter().Infof("removed %s (TLS Bootstrap is complete; prevents a leftover join token)", bootstrap)
	return nil
}

func (p *Phase) ensureService(ctx context.Context, c *phase.Context, sm systemd.ServiceManager, spec *render.Spec, restartNeeded bool) error {
	report := c.Reporter()
	unitContent, hasUnit := kubeletpkg.UnitFile(spec, c.Paths)
	if hasUnit {
		if err := sm.Enable(ctx, kubeletpkg.UnitName); err != nil {
			return p.failKubelet(c, sm, fmt.Errorf("failed to enable %s: %w", kubeletpkg.UnitName, err))
		}
		// 文件没变且服务在运行时不重启：install 的幂等重跑（ActionSync）不应
		// 无谓地打断 kubelet。
		active, activeErr := sm.IsActive(ctx, kubeletpkg.UnitName)
		if restartNeeded || activeErr != nil || !active {
			if err := sm.Restart(ctx, kubeletpkg.UnitName); err != nil {
				return p.failKubelet(c, sm, fmt.Errorf("failed to start %s: %w", kubeletpkg.UnitName, err))
			}
			report.Infof("%s started (unit of %d bytes from the rendered spec)", kubeletpkg.UnitName, len(unitContent))
		} else {
			report.Debugf("%s is already running with unchanged files; not restarting", kubeletpkg.UnitName)
		}
		return nil
	}
	// kubelet builder 与 phase 使用同一个 IsWorker 谓词，Spec 里必然有 unit；
	// 走到这里说明调用方注入了不完整的 Spec。
	return fmt.Errorf("rendered spec has no %s: the kubelet builder must generate a unit for this node", kubeletpkg.UnitName)
}

// failKubelet 在服务动作失败时回滚已写文件，并把回滚结果拼进错误。
func (p *Phase) failKubelet(c *phase.Context, sm systemd.ServiceManager, err error) error {
	if rbErr := p.rollbackFiles(c, sm); rbErr != nil {
		return fmt.Errorf("%w; rollback also failed: %v", err, rbErr)
	}
	return fmt.Errorf("%w (rolled back)", err)
}

// serverSwitchTarget 返回 worker 在当前入口模式下应使用的 apiserver URL。
// localProxy=true 表示本地代理模式，false 表示 externalEndpoints 直连模式。
// ok=false 表示当前节点或模式不适用（master、模式不匹配、没有可切换目标）。
func serverSwitchTarget(c *phase.Context, localProxy bool) (want, desc string, ok bool) {
	if c == nil || c.Cluster == nil {
		return "", "", false
	}
	host, ok := c.Self()
	if !ok || host.IsMaster() {
		return "", "", false
	}
	if c.Cluster.ControlPlane.LocalProxyEnabled() != localProxy {
		return "", "", false
	}
	if localProxy {
		return phase.LocalAPIEndpoint(c), "local proxy", true
	}
	want = controlPlaneEndpoint(c)
	if want == "" {
		return "", "", false
	}
	return want, "control plane endpoint", true
}

// waitLocalProxyReady 等 haproxy 的统计端点可达。haproxy 是 kubelet 管理的
// 静态 Pod，必须先由直连 master 的 kubelet 拉起；它监听 127.0.0.1 上配置的
// apiserver 端口后，才能切换 kubelet.conf，否则重启后的 kubelet 会失去
// apiserver 连接。
func (p *Phase) waitLocalProxyReady(ctx context.Context, c *phase.Context) error {
	address := fmt.Sprintf("127.0.0.1:%d", loadbalancer.LocalProxyStatsPort)
	err := phase.Poll(ctx, p.PollOptions(c, DefaultLocalProxyReadyTimeout, 2*time.Second), func() (bool, error) {
		checkErr := p.health().Check(ctx, controlplane.HealthCheck{
			Scheme: "http", Address: address, Path: "/stats",
		})
		return checkErr == nil, checkErr
	})
	if err != nil {
		return fmt.Errorf("local proxy %s/stats is not ready: %w", address, err)
	}
	return nil
}

// needServerSwitch 报告 worker 的 kubelet.conf 是否还没指向当前入口。
// 读不到 kubelet.conf（TLS Bootstrap 尚未完成）时返回 false，由正常等待流程处理。
func (p *Phase) needServerSwitch(c *phase.Context, localProxy bool) bool {
	want, _, ok := serverSwitchTarget(c, localProxy)
	if !ok {
		return false
	}
	path := c.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil || cfg.CurrentContext == "" || cfg.Contexts[cfg.CurrentContext] == nil {
		return false
	}
	cl, ok := cfg.Clusters[cfg.Contexts[cfg.CurrentContext].Cluster]
	if !ok || cl == nil {
		return false
	}
	return cl.Server != want
}

// switchServer 把 worker 的 kubelet.conf 改指当前入口；文件发生变化时返回
// true，调用方必须重启 kubelet（server URL 只在启动时读取）。
func (p *Phase) switchServer(c *phase.Context, localProxy bool) bool {
	want, desc, ok := serverSwitchTarget(c, localProxy)
	if !ok {
		return false
	}
	path := c.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		c.Reporter().Warnf("failed to read %s; keeping the old endpoint: %v", path, err)
		return false
	}
	if cfg.CurrentContext == "" || cfg.Contexts[cfg.CurrentContext] == nil {
		return false
	}
	cl := cfg.Clusters[cfg.Contexts[cfg.CurrentContext].Cluster]
	if cl == nil || cl.Server == want {
		return false
	}
	cl.Server = want
	// kubeconfig 等价于一份可用凭据：原子写（临时文件 + rename）并保持 0600，
	// 避免 clientcmd.WriteToFile 的半截文件被 kubelet 读到。
	if err := kubeconfig.WriteToFile(path, *cfg); err != nil {
		c.Reporter().Warnf("failed to update %s to point at %s: %v", path, desc, err)
		return false
	}
	c.Reporter().Infof("worker kubelet.conf now points at %s %s", desc, want)
	return true
}

// needLocalProxySwitch 报告 worker 的 kubelet.conf 是否还没指向本地代理。
func (p *Phase) needLocalProxySwitch(c *phase.Context) bool {
	return p.needServerSwitch(c, true)
}

// needControlPlaneSwitch 报告 worker 的 kubelet.conf 是否仍指向旧入口。
// externalEndpoints 模式下 kubelet 直连外部入口，没有本地代理兜底：改 LB 的
// IP 或端口后必须改写 kubelet.conf 并重启 kubelet。
func (p *Phase) needControlPlaneSwitch(c *phase.Context) bool {
	return p.needServerSwitch(c, false)
}

// switchKubeletToLocalProxy 在引导完成后把 worker 的 kubelet kubeconfig 改指
// 本地代理。文件发生变化时返回 true；调用方必须重启 kubelet。
func (p *Phase) switchKubeletToLocalProxy(c *phase.Context) bool {
	return p.switchServer(c, true)
}

// switchToLocalProxyIfReady 把“需要切换 → 等本地代理就绪 → 改指 → 重启 kubelet”
// 收敛成一处（等待 Ready 之前与之后各调用一次）。
//
// 关键顺序：先确认 haproxy 已经在目标端口监听，再改 kubelet.conf。反过来的话，
// kubelet 重启后会通过尚未就绪的本地代理连 apiserver，既无法上报 Ready，也无法
// 再拉起 haproxy 静态 Pod（死锁）。本地代理未就绪不算失败：kubelet 保持旧入口，
// Check 会继续报告未切换，下一次 repair 重试。
func (p *Phase) switchToLocalProxyIfReady(ctx context.Context, c *phase.Context, sm systemd.ServiceManager) (bool, error) {
	if !p.needLocalProxySwitch(c) {
		return false, nil
	}
	if err := p.waitLocalProxyReady(ctx, c); err != nil {
		c.Reporter().Warnf("local proxy is not ready; kubelet is still using the old endpoint and was not switched; rerun node repair after fixing the issue: %v; "+
			"if kubelet.conf already points at 127.0.0.1 and the local proxy cannot recover, use --api-server-endpoint <master>:<port> to repair via a direct apiserver connection", err)
		return false, nil
	}
	if !p.switchKubeletToLocalProxy(c) {
		return false, nil
	}
	if err := sm.Restart(ctx, kubeletpkg.UnitName); err != nil {
		return false, fmt.Errorf("failed to restart kubelet after switching to the local proxy: %w", err)
	}
	c.Reporter().Infof("kubelet restarted to use the local proxy endpoint %s", phase.LocalAPIEndpoint(c))
	return true, nil
}

// switchKubeletToControlPlaneEndpoint 把 worker 的 kubelet.conf 改指当前
// externalEndpoints[0]。文件发生变化时返回 true；调用方必须重启 kubelet。
func (p *Phase) switchKubeletToControlPlaneEndpoint(c *phase.Context) bool {
	return p.switchServer(c, false)
}

// controlPlaneEndpoint 返回 externalEndpoints[0] 的规范 URL。
// 只在关闭本地代理（externalEndpoints 非空）时使用。
func controlPlaneEndpoint(c *phase.Context) string {
	if c == nil || c.Cluster == nil {
		return ""
	}
	ep, ok := c.Cluster.ExternalEndpointsAPIEndpoint(c.Cluster.APIServerPort())
	if !ok {
		return ""
	}
	return ep
}

// kubeletSpec 把节点渲染出的 spec 投影到 kubelet 组件所拥有的文件上。
func kubeletSpec(spec *render.Spec) *render.Spec {
	return &render.Spec{
		Node:      spec.Node,
		ClusterID: spec.ClusterID,
		Release:   spec.Release,
		Files:     kubeletpkg.DesiredFiles(spec),
	}
}

// changes 把实际状态与期望的 kubelet 文件做比较。
// old 由两部分合成：本机 desired 快照里的 kubelet 文件（用于发现“这一代不
// 需要、必须删除的文件”，快照由 install/repair 维护）+ 磁盘上的真实内容
// （用于发现漂移）。两者都有的文件以真实内容为准，这样漂移的文件也会被重写，
// 而不是因为“快照没变”被跳过。
func (p *Phase) changes(c *phase.Context, spec *render.Spec) []render.FileChange {
	base, err := render.NewStore(c.Paths).Restore()
	if err != nil {
		c.Reporter().Debugf("failed to read the desired snapshot (treating as first install): %v", err)
		base = nil
	}
	if base != nil {
		base = kubeletSpec(base)
	}
	// 与 live 合并是唯一实现（internal/render.OverlayLive），network phase 共用它：
	// 快照没变但磁盘被改过时也必须重写。
	return render.ComputeChanges(render.OverlayLive(base, spec), spec)
}

// wait 阻塞到 kubelet 可用为止。
// master：kubelet 在 control-plane 之后启动，apiserver 已存在，但注册由
// mark-control-plane 确认，这里仍只等本机 healthz。worker：集群已存在，等
// TLS Bootstrap 完成并注册（只因 CNI 未就绪的 NotReady 视为完成，见
// AllowNetworkNotReady）。clientFn 是惰性构造的 NodeClient 工厂（见 clientOnce）。
func (p *Phase) wait(ctx context.Context, c *phase.Context, node string, master bool, clientFn kubeletpkg.NodeClientFactory) error {
	report := c.Reporter()
	knobs := p.WaitKnobs
	opts := kubeletpkg.WaitOptions{
		Node:      node,
		Master:    master,
		LocalOnly: master,
		Paths:     c.Paths,
		// Timeout 的默认在 phase 侧收敛；PollInterval 的默认（2s）由
		// kubeletpkg.WaitForBootstrap 自己兜底，这里原样透传。
		Timeout:      knobs.TimeoutOrDefault(kubeletpkg.DefaultBootstrapTimeout),
		PollInterval: knobs.Interval,
		Sleep:        knobs.ResolveSleep(),
		Now:          knobs.ResolveClock(c),
		Health:       p.health(),
		Report:       func(format string, args ...any) { report.Infof(format, args...) },
		NodeClient:   clientFn,
	}
	if err := kubeletpkg.WaitForBootstrap(ctx, opts); err != nil {
		return fmt.Errorf("failed to wait for kubelet readiness: %w", err)
	}
	return nil
}

// reconcileServingCSRs 让 kubelet serving TLS 收敛（见 internal/kubelet/servingcsr.go）。
//
// kubelet-config 开启 serverTLSBootstrap 后，kubelet 会发起 kubernetes.io/kubelet-serving
// CSR，而 kube-controller-manager 永不自动批准这个 signer；没人批准时 kubelet 一直
// 用自签证书，apiserver（--kubelet-certificate-authority）会拒绝 logs/exec 请求。
// 持有 admin 凭据的节点（master）在这里审批：自己的 CSR + 集群里其它节点积压的
// CSR；worker 只有 kubelet.conf 身份，没有审批权限，只能告警并指向 master。
// 本步骤从不使 phase 失败：审批不成功时 Check 会继续报告未收敛。
func (p *Phase) reconcileServingCSRs(ctx context.Context, c *phase.Context, clientFn kubeletpkg.NodeClientFactory) {
	report := c.Reporter()
	enabled, err := kubeletpkg.ServerTLSBootstrapEnabled(c.Paths)
	if err != nil {
		report.Debugf("failed to read kubelet configuration (%v); skipping serving CSR approval", err)
		return
	}
	if !enabled {
		report.Debugf("serverTLSBootstrap is not enabled for kubelet; serving certificate stays self-signed")
		return
	}
	nc, err := clientFn(ctx)
	if err != nil || nc == nil {
		report.Debugf("Kubernetes client not available yet (%v); skipping serving CSR approval", err)
		return
	}
	host, _ := c.Self()
	master := host != nil && host.IsMaster()
	if kubeletpkg.ServingCertIssuedByCA(c.Paths) && !master {
		// 本机证书已签发，且没有集群级审批职责。
		return
	}
	if !master {
		// worker 只有 kubelet.conf 身份：它可以创建/查询自己的 CSR，但没有
		// certificatesigningrequests/approval 的 update 权限。早退并明确告警，
		// 不要先尝试审批再等满超时（真机实测：update 被 Forbidden 后一直重试，
		// 最后报“1m0s 内没有签发”，把权限问题伪装成了超时）。
		p.servingAcknowledged = true
		report.Warnf("node is available; the kubelet serving certificate must be approved by a master (only affects kubectl logs/exec/port-forward). " +
			"Run `kphase node repair` on a master (it approves backlogged serving CSRs in the cluster), " +
			"or use `kubectl certificate approve`")
		return
	}
	// 先探测一次权限：admin 凭据被裁剪或 kubeconfig 指向错误身份时立刻告警退出，
	// 不进入有界等待。
	if _, err := nc.PendingServingCSRs(ctx); err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			report.Warnf("current credentials cannot approve kubelet serving CSRs: verify this host uses the master's admin.conf, " +
				"or run `kphase node repair` on a master")
			return
		}
		report.Debugf("failed to query serving CSRs (%v); skipping approval", err)
		return
	}
	var lastRejected []string
	err = phase.Poll(ctx, p.PollOptions(c, DefaultServingCSRTimeout, 2*time.Second), func() (bool, error) {
		approved, rejected, err := nc.ApproveServingCSRs(ctx)
		if err != nil {
			return false, err
		}
		lastRejected = rejected
		if approved > 0 {
			report.Infof("approved %d kubelet serving CSRs", approved)
		}
		if kubeletpkg.ServingCertIssuedByCA(c.Paths) {
			// 本机证书已签发即结束：其它节点未通过的 CSR 已在上面告警，
			// 它们会让本 phase 的 Check 继续报告未收敛，下一次 repair 再试。
			return true, nil
		}
		if len(rejected) > 0 {
			return false, fmt.Errorf("%d serving CSRs failed validation", len(rejected))
		}
		return false, fmt.Errorf("serving CSR has not been issued yet (waiting for %s to appear)", kubeletpkg.ServingCertPath(c.Paths))
	})
	for _, r := range lastRejected {
		report.Warnf("kubelet serving CSR failed validation and was not approved: %s; inspect it and approve with `kubectl certificate approve`", r)
	}
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	if !kubeletpkg.ServingCertIssuedByCA(c.Paths) {
		report.Warnf("kubelet serving certificate was not issued by the cluster CA within %s (serving CSR not approved/issued): %v; "+
			"apiserver will reject kubectl logs/exec; run `kphase node repair` on a master or use `kubectl certificate approve`",
			DefaultServingCSRTimeout, err)
	}
}

// rollbackFiles 恢复 Run 写过的文件并重启 unit。
func (p *Phase) rollbackFiles(c *phase.Context, sm systemd.ServiceManager) error {
	applied := p.takeApplied()
	if len(applied) == 0 {
		return nil
	}
	if err := render.Rollback(applied); err != nil {
		return fmt.Errorf("failed to roll back kubelet files: %w", err)
	}
	c.Reporter().Warnf("rolled kubelet files back to their state before this phase run")
	if sm != nil {
		// 回滚可能发生在 ctx 被取消之后，这里用独立上下文尽力恢复服务。
		if err := sm.Restart(context.Background(), kubeletpkg.UnitName); err != nil {
			c.Reporter().Warnf("failed to restart %s after rollback: %v", kubeletpkg.UnitName, err)
		}
	}
	return nil
}

func (p *Phase) remember(applied []render.AppliedChange) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.applied = append(p.applied, applied...)
}

func (p *Phase) takeApplied() []render.AppliedChange {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.applied
	p.applied = nil
	return out
}

// installer 返回本 phase 的二进制安装器。
func (p *Phase) installer(c *phase.Context) *kubeletpkg.BinaryInstaller {
	if p.Installer != nil {
		return p.Installer
	}
	return &kubeletpkg.BinaryInstaller{
		Paths:   c.Paths,
		Release: c.Release,
		BOM:     c.BOM,
		Report:  func(format string, args ...any) { c.Reporter().Debugf(format, args...) },
	}
}

// serviceManager 返回本 phase 的服务管理器。
func (p *Phase) serviceManager(c *phase.Context) systemd.ServiceManager {
	if p.ServiceManager != nil {
		return p.ServiceManager
	}
	return systemd.UnitController{Runner: execx.Default(), Report: c.Reporter(), Timeout: 30 * time.Second}
}

// nodeClient 返回本 phase 的 Node 就绪客户端。
func (p *Phase) nodeClient(c *phase.Context) (kubeletpkg.NodeClient, error) {
	if p.NodeClient != nil {
		return p.NodeClient, nil
	}
	host, ok := c.Self()
	if !ok {
		return nil, fmt.Errorf("cannot determine this host's node identity")
	}
	// master 用 admin.conf（kubeconfig 阶段已直签）；worker 用 kubelet.conf
	// （TLS Bootstrap 的产物）。两者都不能用 bootstrap 令牌身份读取 Node。
	name := constants.AdminKubeconfigName
	if !host.IsMaster() {
		name = constants.KubeletKubeconfigName
	}
	conf := c.Paths.KubeconfigPath(name)
	if !fsutil.FileExists(conf) {
		if host.IsMaster() {
			return nil, fmt.Errorf("missing %s: run the `kubeconfig` phase first", conf)
		}
		return nil, fmt.Errorf("missing %s: the worker must complete TLS Bootstrap first (confirm the bootstrap token is approved: kubectl get csr)", conf)
	}
	restConfig, err := clientcmd.BuildConfigFromFlags("", conf)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", conf, err)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}
	nc := kubeletpkg.NewNodeClient(client, kubeletVersion(c))
	if c.Cluster != nil {
		nc.ServiceCIDR = c.Cluster.Network.ServiceCIDR
	}
	// master 持有 admin.conf，是集群里唯一能审批 serving CSR 的位置：不限定节点，
	// 连同其它节点积压的 CSR 一起审批；worker 只看自己的。
	nc.Node = c.NodeName()
	if host.IsMaster() {
		nc.Node = ""
	}
	// kubelet phase 先于 network phase：只因 CNI 未就绪的 NotReady 视为
	// kubelet 已完成，网络就绪由 network phase 与最终验收负责。
	nc.AllowNetworkNotReady = true
	return nc, nil
}

// kubeletVersion 返回 BOM 中的 kubelet 版本。
func kubeletVersion(c *phase.Context) string {
	if c.BOM == nil {
		return ""
	}
	return c.BOM.ComponentVersion(constants.ComponentKubelet)
}

func (p *Phase) health() controlplane.HealthChecker {
	if p.Health != nil {
		return p.Health
	}
	return controlplane.NewHTTPChecker()
}
