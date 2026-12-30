package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// PhaseName 是 `runtime` phase 的名称。
const PhaseName = "runtime"

// restartMarkerName 是“运行时配置已写、尚未成功重启”的标记名。
const restartMarkerName = "runtime"

// 默认等待参数：containerd 首次启动要建 snapshotter 与 sandbox 镜像。
const (
	// DefaultTimeout 是等待 CRI 应答的上限。
	DefaultTimeout = 60 * time.Second
	// DefaultPollInterval 是两次探测之间的间隔。
	DefaultPollInterval = 2 * time.Second
)

func init() { phase.MustRegister(&Phase{}) }

// Phase 安装并配置本节点上的容器运行时。
type Phase struct {
	// ProviderFactory 构造 provider；nil 时按 ProviderOptions 构造。
	ProviderFactory func(c *phase.Context) (kphaseruntime.Provider, error)
	// ProviderOptions 是默认 provider 的构造参数。
	ProviderOptions kphaseruntime.Options
	// Commands 执行外部命令；nil 使用当前平台的默认实现。
	Commands kphaseruntime.CommandRunner
	// Services 执行 systemd 动作；nil 使用当前平台的默认实现。
	Services kphaseruntime.ServiceManager
	// WaitKnobs 统一等待循环的超时/间隔/睡眠/时钟注入（见 phase.WaitKnobs）。
	// 默认超时 DefaultTimeout、间隔 DefaultPollInterval。
	phase.WaitKnobs
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 实现 phase.Phase：只有 worker 角色才需要容器运行时
// （纯控制面 master 不装 kubelet/containerd/CNI，不跑业务 Pod）。
func (p *Phase) Applies(c *phase.Context) bool {
	host, ok := c.Self()
	return ok && host.IsWorker()
}

// Check 报告运行时、CNI 插件和受管配置是否就绪；未就绪返回 false。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	if pending := phase.HasPendingRestart(c, restartMarkerName); pending {
		c.Reporter().Debugf("runtime configuration written and awaiting restart; rerun the phase")
		return false, nil
	}
	if phase.ReleaseChanged(c) {
		c.Reporter().Debugf("release changed (%s -> %s): runtime binary changed; restart containerd", c.PreviousRelease, c.Release)
		return false, nil
	}
	spec, err := p.desiredSpec(c)
	if err != nil {
		return false, err
	}
	prov, err := p.provider(c)
	if err != nil {
		return false, err
	}
	if missing := kphaseruntime.MissingBinaries(c.Paths, p.ProviderOptions.InstallDir, kphaseruntime.Binaries(c.BOM)); len(missing) > 0 {
		c.Reporter().Debugf("runtime not ready: missing binaries %v", missing)
		return false, nil
	}
	if missing := kphaseruntime.MissingCNIPlugins(c.Paths, c.BOM); len(missing) > 0 {
		c.Reporter().Debugf("runtime not ready: missing CNI plugins %v", missing)
		return false, nil
	}
	// 与 control-plane/etcd 一致：只有 bundle load 产生的物料（带 meta）才
	// 能做来源摘要校验；手工布局无 sha，不伪造一个“与物料不一致”的结论。
	if meta, err := artifact.LoadMetaOptional(artifact.ResolveMaterialDir(c.Paths.Artifacts(), c.Material(), runtime.GOOS, runtime.GOARCH)); err != nil {
		c.Reporter().Debugf("failed to read runtime artifact manifest: %v", err)
		return false, nil
	} else if meta != nil {
		if drift := kphaseruntime.InstalledBinaryDrift(c.Paths, p.ProviderOptions.InstallDir, c.BOM, c.Material()); len(drift) > 0 {
			c.Reporter().Debugf("runtime binaries do not match the artifacts (reinstall required): %v", drift)
			return false, nil
		}
	}
	st, err := prov.Status(ctx)
	if err != nil {
		c.Reporter().Debugf("runtime not ready: %v", err)
		return false, nil
	}
	if !st.Running {
		return false, nil
	}
	// containerd.service 不在 render.Spec 里（它是 runtime 包自己渲染的），
	// 所以这里必须单独比较 unit 内容并确认已 enable；否则改 unit 或手工
	// disable 后 repair 会静默跳过。
	unitPath := c.Paths.Resolve(kphaseruntime.UnitPath)
	want, err := kphaseruntime.RenderUnit()
	if err != nil {
		return false, err
	}
	got, err := os.ReadFile(unitPath)
	if err != nil || string(got) != string(want) {
		c.Reporter().Debugf("containerd.service content is missing or does not match the expected content; rewrite required")
		return false, nil
	}
	if ec, ok := p.services().(interface {
		IsEnabled(context.Context, string) (bool, error)
	}); ok {
		enabled, err := ec.IsEnabled(ctx, kphaseruntime.DefaultServiceName)
		if err != nil {
			return false, err
		}
		if !enabled {
			c.Reporter().Debugf("containerd.service is not enabled at boot; rerun the phase")
			return false, nil
		}
	}
	if want := kphaseruntime.DesiredConfigHash(spec); want != "" && st.ConfigHash != want {
		c.Reporter().Debugf("runtime configuration does not match the desired state (actual %s, expected %s)", st.ConfigHash, want)
		return false, nil
	}
	if !p.imagesImported(ctx, c, prov) {
		c.Reporter().Debugf("artifact images are missing from the runtime or have not been imported yet")
		return false, nil
	}
	hooks := postRuntimeHooks(c)
	if len(hooks) > 0 && !postRuntimeHooksDone(c, hooks) {
		c.Reporter().Debugf("postRuntime hooks have not completed for the current configuration; rerun the phase")
		return false, nil
	}
	return true, nil
}

// imagesLayout 返回物料里的 OCI layout 目录；没有可导入的布局时返回空。
func imagesLayout(c *phase.Context) string {
	if c == nil || c.Material() == "" || c.Paths.Kphase() == "" {
		return ""
	}
	return filepath.Join(artifact.ResolveMaterialDir(c.Paths.Artifacts(), c.Material(), runtime.GOOS, runtime.GOARCH), "images")
}

// imagesState 记录“这个 release 的哪份归档、哪些镜像已经被导入”。
// sentinel 按物料身份（material key）命名：同一物料线的新修订共用一份记录，
// 物料变化则重新导入；记录里还带归档摘要，同物料重新出包也会重新导入。
type imagesState struct {
	ArchiveSHA256 string   `json:"archiveSHA256,omitempty"`
	References    []string `json:"references"`
}

// imagesSentinel 是镜像导入状态文件路径。
func imagesSentinel(c *phase.Context) string {
	return filepath.Join(c.Paths.State(), "images-"+c.Material()+".json")
}

// currentImageState 返回当前物料归档摘要与镜像引用集合。
func currentImageState(c *phase.Context) (imagesState, error) {
	st := imagesState{}
	complete := filepath.Join(artifact.ResolveMaterialDir(c.Paths.Artifacts(), c.Material(), runtime.GOOS, runtime.GOARCH), artifact.CompleteName)
	if data, err := os.ReadFile(complete); err == nil {
		var loaded artifact.Complete
		if jsonx.Unmarshal(data, &loaded) == nil {
			st.ArchiveSHA256 = loaded.SHA256
		}
	}
	dir := imagesLayout(c)
	if dir == "" {
		return st, nil
	}
	refs, err := ocilayout.References(dir)
	if err != nil {
		return imagesState{}, err
	}
	sort.Strings(refs)
	st.References = refs
	return st, nil
}

// imagesStateMatches 报告 sentinel 是否记录了当前归档摘要与引用集合；
// 命中时返回当前状态，调用方无需再读一遍 layout。
func imagesStateMatches(c *phase.Context) (imagesState, bool) {
	data, err := os.ReadFile(imagesSentinel(c))
	if err != nil {
		return imagesState{}, false
	}
	var recorded imagesState
	if jsonx.Unmarshal(data, &recorded) != nil {
		return imagesState{}, false
	}
	current, err := currentImageState(c)
	if err != nil {
		return imagesState{}, false
	}
	if recorded.ArchiveSHA256 != current.ArchiveSHA256 {
		return imagesState{}, false
	}
	if len(recorded.References) != len(current.References) {
		return imagesState{}, false
	}
	for i := range recorded.References {
		if recorded.References[i] != current.References[i] {
			return imagesState{}, false
		}
	}
	return current, true
}

// imagesImported 报告物料镜像是否已经按当前归档/引用集合导入，并且当前
// containerd 里确实存在这些镜像。sentinel 只是本地历史记录，不能替代
// containerd 的真实状态：数据目录重建、ctr images prune 或镜像 GC/误删后
// sentinel 仍在，但镜像已经没了。查询失败按未收敛处理（不能当作已完成）。
func (p *Phase) imagesImported(ctx context.Context, c *phase.Context, prov kphaseruntime.Provider) bool {
	dir := imagesLayout(c)
	if dir == "" || !fsutil.FileExists(filepath.Join(dir, ocilayout.LayoutFile)) {
		return true
	}
	current, ok := imagesStateMatches(c)
	if !ok {
		return false
	}
	if len(current.References) == 0 {
		return true
	}
	missing, err := prov.MissingImages(ctx, current.References)
	if err != nil {
		c.Reporter().Debugf("failed to verify artifact images in containerd: %v", err)
		return false
	}
	if len(missing) > 0 {
		c.Reporter().Debugf("containerd is missing %d artifact images: %v", len(missing), missing)
		return false
	}
	return true
}

// writeImagesState 记录本次成功导入的归档摘要与镜像引用。
func writeImagesState(c *phase.Context, refs []string) error {
	current, err := currentImageState(c)
	if err != nil {
		return err
	}
	current.References = append([]string(nil), refs...)
	sort.Strings(current.References)
	data, err := jsonx.MarshalIndent(current)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(imagesSentinel(c)), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(imagesSentinel(c), append(data, '\n'), 0o600)
}

// importBundleImages 在 containerd 就绪后导入物料里的镜像。
// 这是干净节点能离线 join 的关键：kubelet 在注册前需要 pause，worker 的
// Service 代理需要 kube-proxy；这些镜像都在已导入的物料里，不能等 join 完成。
func (p *Phase) importBundleImages(ctx context.Context, c *phase.Context, prov kphaseruntime.Provider) error {
	dir := imagesLayout(c)
	if dir == "" || !fsutil.FileExists(filepath.Join(dir, ocilayout.LayoutFile)) {
		return nil
	}
	// ctr 默认连 containerd 的默认 socket；显式带上运行时的 CRI socket，
	// 非默认布局下也不会导到另一个 daemon 里。
	importer := kphaseruntime.CTRImageImporter{Address: kphaseruntime.DefaultCRISocket, Commands: p.Commands}
	if p.imagesImported(ctx, c, prov) {
		c.Reporter().Debugf("artifact images were already imported for the current archive (%s)", imagesSentinel(c))
		return nil
	}
	refs, err := ocilayout.References(dir)
	if err != nil {
		return fmt.Errorf("failed to read artifact image list: %w", err)
	}
	if len(refs) == 0 {
		c.Reporter().Debugf("artifact OCI layout contains no images; skipping import")
		return writeImagesState(c, nil)
	}
	c.Reporter().Infof("importing %d images from artifacts (%s)", len(refs), dir)
	if err := ocilayout.LoadImages(ctx, dir, refs, "containerd", importer); err != nil {
		return fmt.Errorf("failed to import artifact images (kubelet/kube-proxy/CoreDNS will be missing images): %w", err)
	}
	if err := writeImagesState(c, refs); err != nil {
		return fmt.Errorf("failed to record image import state: %w", err)
	}
	c.Reporter().Infof("imported %d offline images", len(refs))
	return nil
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览将要安装的二进制、配置变更
// 与重启判定。只用只读接口（文件系统比较），不调用 provider 的 Install/ApplyConfig，
// 不写文件、不执行命令、不调用 systemd。
func (p *Phase) DescribeDryRun(_ context.Context, c *phase.Context) ([]string, error) {
	spec, err := p.desiredSpec(c)
	if err != nil {
		return nil, err
	}
	service := kphaseruntime.DefaultServiceName
	var names []string
	for _, b := range kphaseruntime.Binaries(c.BOM) {
		names = append(names, b.Name)
	}
	lines := []string{fmt.Sprintf("will install runtime binaries %v and %d CNI plugins (release %s)",
		names, len(kphaseruntime.CNIPlugins(c.BOM)), c.Release)}
	if missing := kphaseruntime.MissingBinaries(c.Paths, p.ProviderOptions.InstallDir, kphaseruntime.Binaries(c.BOM)); len(missing) > 0 {
		lines = append(lines, fmt.Sprintf("binaries not installed yet: %v", missing))
	}
	changed, err := p.runtimeConfigChanged(c, spec)
	if err != nil {
		return nil, err
	}
	if changed {
		lines = append(lines, "will write runtime configuration (config.toml changed: restart; certs.d only changed: hot reload)")
	} else {
		lines = append(lines, "runtime configuration is up to date")
	}
	why := ""
	switch {
	case phase.HasPendingRestart(c, restartMarkerName):
		why = "previous restart did not complete"
	case phase.ReleaseChanged(c):
		why = "release changed: binary changed"
	}
	if why != "" {
		lines = append(lines, fmt.Sprintf("will restart %s (%s)", service, why))
	} else {
		lines = append(lines, fmt.Sprintf("%s will not be restarted while running with unchanged configuration", service))
	}
	lines = append(lines, "will wait for CRI readiness and import artifact images")
	return lines, nil
}

// Run 安装、配置并启动本节点的运行时。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	report := c.Reporter()
	spec, err := p.desiredSpec(c)
	if err != nil {
		return err
	}
	prov, err := p.provider(c)
	if err != nil {
		return err
	}
	if err := p.installRuntime(ctx, prov, report); err != nil {
		return err
	}

	pendingBefore := phase.HasPendingRestart(c, restartMarkerName)
	forceRestart, err := p.markRuntimeRestart(c, prov, spec, pendingBefore)
	if err != nil {
		return err
	}
	services := p.services()
	// unit 可能在 Install 中被改写；ApplyConfig 的 DecisionRestart 会立刻
	// systemctl restart。必须先让 systemd 重新读取 unit，否则 restart 使用的是
	// 已加载旧 unit 的内存定义（之后 daemon-reload + start 对 active unit 是
	// no-op），新 unit 永远不生效。放在 marker 之后：reload 失败时 Check 仍会
	// 发现待重启并重试。
	if err := services.DaemonReload(ctx); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed: %w; check that units under /etc/systemd/system have valid syntax", err)
	}
	plan, err := p.configure(ctx, prov, spec)
	if err != nil {
		return err
	}
	if err := p.handleConfigDecision(c, report, plan, forceRestart); err != nil {
		return err
	}
	if err := p.reconcileService(ctx, c, prov, services, pendingBefore, plan); err != nil {
		return err
	}
	if err := p.waitForRuntime(ctx, prov, c); err != nil {
		return err
	}
	if err := p.importBundleImages(ctx, c, prov); err != nil {
		return err
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	report.Infof("runtime %s is ready (socket %s)", kphaseruntime.DefaultServiceName, kphaseruntime.DefaultCRISocket)
	return p.runPostRuntimeHooks(ctx, c, report)
}

// installRuntime 安装运行时二进制并报告步骤结果。
func (p *Phase) installRuntime(ctx context.Context, prov kphaseruntime.Provider, report output.Reporter) error {
	finish := report.Step("Install runtime binaries")
	installErr := prov.Install(ctx)
	finish(installErr)
	return installErr
}

// markRuntimeRestart 在写配置/重启前落下待重启标记，返回本次是否必须补一次
// restart。plan 还没有：只看“与配置无关”的重启理由（待重启标记、二进制被
// 改写、release 变化）。它们也要落标记：进程若在 Install 与 restart 之间被杀，
// 下一次 Check 必须知道运行时还在跑旧文件。先落标记再写配置：ApplyConfig
// 内部是“写文件 → 重启”，进程若在两者之间被杀，下一次 Check 必须知道运行时
// 还没加载新配置。
func (p *Phase) markRuntimeRestart(c *phase.Context, prov kphaseruntime.Provider, spec *render.Spec, pendingBefore bool) (bool, error) {
	service := kphaseruntime.DefaultServiceName
	forceRestart := p.needsRestart(c, prov, pendingBefore, nil)
	changed, err := p.runtimeConfigChanged(c, spec)
	if err != nil {
		return false, err
	}
	if changed || forceRestart {
		if err := phase.WriteRestartMarker(c, restartMarkerName, []string{service},
			"runtime configuration or binaries updated; waiting for containerd restart"); err != nil {
			return false, err
		}
	}
	return forceRestart, nil
}

// handleConfigDecision 打印配置应用判定；只热加载/无变化时可立即清掉标记。
func (p *Phase) handleConfigDecision(c *phase.Context, report output.Reporter, plan *kphaseruntime.Plan, forceRestart bool) error {
	if plan == nil {
		return nil
	}
	reportDecision(report, plan.Decision)
	// 只改 certs.d 时 ApplyConfig 只做热加载、不重启；标记可以立即清掉。
	// 上一次“写配置后重启失败”与 release 变化留下的标记不能被 Reload/None
	// 清掉：本次没有配置变化时 ApplyConfig 不会重启，必须由下面显式补一次 restart。
	if !forceRestart && (plan.Decision == kphaseruntime.DecisionReload || plan.Decision == kphaseruntime.DecisionNone) {
		return phase.ClearRestartMarker(c, restartMarkerName)
	}
	return nil
}

// reconcileService 启用运行时 unit，并在需要时补一次 restart。
func (p *Phase) reconcileService(ctx context.Context, c *phase.Context, prov kphaseruntime.Provider, services kphaseruntime.ServiceManager, pendingBefore bool, plan *kphaseruntime.Plan) error {
	service := kphaseruntime.DefaultServiceName
	if err := services.Action(ctx, service, "enable"); err != nil {
		return fmt.Errorf("failed to enable %s at boot: %w; confirm systemd is available (systemctl enable %s)", service, err, service)
	}
	action := "start"
	if p.needsRestart(c, prov, pendingBefore, plan) && (plan == nil || plan.Decision != kphaseruntime.DecisionRestart) {
		// start 对 active unit 是 no-op，旧进程会一直用旧配置/旧二进制，所以直接 restart。
		// ApplyConfig 已判定 restart 的情况它自己已经重启过（在 Install 之后），不重复。
		action = "restart"
	}
	if err := services.Action(ctx, service, action); err != nil {
		return fmt.Errorf("failed to %s %s: %w; check journalctl -u %s and free space on the partition containing /var/lib/containerd", action, service, err, service)
	}
	return nil
}

// runPostRuntimeHooks 执行 postRuntime 钩子并记录摘要；没有钩子时清理旧记录。
func (p *Phase) runPostRuntimeHooks(ctx context.Context, c *phase.Context, report output.Reporter) error {
	hooks := postRuntimeHooks(c)
	if len(hooks) == 0 {
		if err := os.Remove(postRuntimeHookPath(c)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove stale postRuntime hook record: %w", err)
		}
		return nil
	}
	// 先写 pending：钩子失败时旧的成功摘要不能留在盘上，否则下一次
	// Check 会误以为已完成并跳过重试。
	if err := writePostRuntimeHookRecord(c, "pending"); err != nil {
		return fmt.Errorf("failed to record postRuntime hook state: %w", err)
	}
	if err := hostinit.RunHooks(ctx, hooks, report.Infof); err != nil {
		return fmt.Errorf("postRuntime hook failed: %w", err)
	}
	if err := writePostRuntimeHookRecord(c, postRuntimeHookDigest(hooks)); err != nil {
		return fmt.Errorf("failed to record postRuntime hook completion: %w", err)
	}
	return nil
}

// runtimeConfigChanged 报告运行时受管配置是否与磁盘不同。
// 与 ApplyConfig 使用同一份 LiveSpec/ManagedFiles/ComputeChanges（含"只管配置里
// 声明的 registry host"的口径），避免“标记判断”和“实际应用”看到不同的差异集合。
func (p *Phase) runtimeConfigChanged(c *phase.Context, spec *render.Spec) (bool, error) {
	current, err := kphaseruntime.LiveSpec(c.Paths, kphaseruntime.ManagedRegistryHosts(runtimeSpec(c)))
	if err != nil {
		return false, err
	}
	desired := &render.Spec{Files: kphaseruntime.ManagedFiles(spec)}
	return len(render.ComputeChanges(current, desired)) > 0, nil
}

// needsRestart 报告 Run 在 ApplyConfig 之外是否还要补一次 restart：
//   - 上一次“写配置后重启失败”留下的待重启标记；
//   - 本次 Install 改写了运行时二进制或 unit（InstallReporter），正在运行的进程
//     还是旧文件；即使配置没变也必须重启，否则升级要等到下次配置变化才生效；
//   - release 变化（node.yaml 记录的 release 与本次不同）。
//
// Run 不在 dry-run 下执行（Runner 只跑 Check），这里不再判断 c.DryRun。
func (p *Phase) needsRestart(c *phase.Context, prov kphaseruntime.Provider, pendingBefore bool, plan *kphaseruntime.Plan) bool {
	if pendingBefore {
		return true
	}
	if plan != nil && plan.Decision == kphaseruntime.DecisionRestart {
		// ApplyConfig 已经在 Install 之后重启过。
		return false
	}
	if reporter, ok := prov.(kphaseruntime.InstallReporter); ok && reporter.InstallRewroteRuntime() {
		if c.Reporter() != nil {
			c.Reporter().Infof("runtime binaries or unit updated: restarting %s even though configuration is unchanged", kphaseruntime.DefaultServiceName)
		}
		return true
	}
	return c.PreviousRelease != "" && c.PreviousRelease != c.Material()
}

// configure 应用运行时配置并拿到重启/热加载判定。
func (p *Phase) configure(ctx context.Context, prov kphaseruntime.Provider, spec *render.Spec) (*kphaseruntime.Plan, error) {
	return prov.ApplyConfig(ctx, spec)
}

// waitForRuntime 有界轮询运行时：unit active + socket/API 可用。
func (p *Phase) waitForRuntime(ctx context.Context, prov kphaseruntime.Provider, c *phase.Context) error {
	opts := p.PollOptions(c, DefaultTimeout, DefaultPollInterval)
	timeout := opts.Timeout
	var lastErr error
	err := phase.Poll(ctx, opts, func() (bool, error) {
		st, err := prov.Status(ctx)
		if err != nil {
			lastErr = err
			return false, err
		}
		if st.Running {
			c.Reporter().Debugf("runtime ready: %s", st.Message)
			return true, nil
		}
		lastErr = nil
		return false, nil
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}

	socket := kphaseruntime.DefaultCRISocket
	service := kphaseruntime.DefaultServiceName
	checks := fmt.Sprintf("confirm %s is listening on the socket (journalctl -u %s) and the partition containing /var/lib/containerd has enough free space", service, service)
	msg := fmt.Sprintf("%s not ready: socket %s did not respond within %s; %s", service, socket, timeout, checks)
	if lastErr != nil {
		return fmt.Errorf("%s; last error: %v", msg, lastErr)
	}
	return errors.New(msg)
}

// desiredSpec 渲染本节点的期望状态。
func (p *Phase) desiredSpec(c *phase.Context) (*render.Spec, error) {
	spec, err := phase.DesiredSpec(c)
	if err != nil {
		return nil, fmt.Errorf("failed to render desired state: %w", err)
	}
	return spec, nil
}

// provider 返回本节点的运行时 provider。
func (p *Phase) provider(c *phase.Context) (kphaseruntime.Provider, error) {
	if p.ProviderFactory != nil {
		return p.ProviderFactory(c)
	}
	opts := p.ProviderOptions
	opts.Paths = c.Paths
	if c.BOM != nil {
		opts.BOM = c.BOM
	}
	opts.MaterialKey = c.Material()
	if opts.Report == nil {
		opts.Report = c.Reporter()
	}
	if opts.Commands == nil {
		opts.Commands = p.Commands
	}
	if opts.Services == nil {
		opts.Services = p.Services
	}
	if opts.Now == nil {
		opts.Now = p.ResolveClock(c)
	}
	return kphaseruntime.NewProvider(runtimeSpec(c), opts), nil
}

// runtimeSpec 返回本节点的运行时配置。
func runtimeSpec(c *phase.Context) clusterconfig.RuntimeSpec {
	if c == nil || c.Cluster == nil {
		return clusterconfig.RuntimeSpec{}
	}
	return c.Cluster.Worker.Runtime
}

func (p *Phase) services() kphaseruntime.ServiceManager {
	if p.Services != nil {
		return p.Services
	}
	return kphaseruntime.DefaultServiceManager()
}

// reportDecision 把重启/热加载判定写进日志，便于操作者核对。
func reportDecision(r output.Reporter, d kphaseruntime.ConfigDecision) {
	switch d {
	case kphaseruntime.DecisionRestart:
		r.Infof("runtime configuration updated: config.toml changed; containerd restart required")
	case kphaseruntime.DecisionReload:
		r.Infof("runtime configuration updated: only certs.d changed; containerd hot reloads without restart")
	case kphaseruntime.DecisionNone:
	}
}
