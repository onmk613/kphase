package localproxy

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/loadbalancer"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `local-proxy` phase 的名称。
const PhaseName = "local-proxy"

func init() { phase.MustRegister(&Phase{}) }

// Phase 应用本节点的 worker 本地代理。
type Phase struct {
	// HTTP 探测本地代理统计端点（只用于诊断，不参与完成判定）。
	HTTP loadbalancer.HTTPGetter
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 实现 phase.Phase：master 直连本机 apiserver，因此本地代理只在 worker 上需要。
func (p *Phase) Applies(c *phase.Context) bool {
	if c == nil {
		return false
	}
	if c.Cluster == nil {
		return false
	}
	host, ok := c.Self()
	if !ok {
		// 身份还没建立时（install 早期）不阻断流程：由 Run 里的渲染判断兜底。
		return true
	}
	return !host.IsMaster()
}

// proxy 返回本节点的本地代理渲染器。
func (p *Phase) proxy(c *phase.Context) (*loadbalancer.LocalProxy, error) {
	return loadbalancer.NewLocalProxy(c.RenderContext())
}

// desired 返回本节点渲染出的期望状态。
func (p *Phase) desired(c *phase.Context) (*render.Spec, []loadbalancer.Backend, error) {
	lp, err := p.proxy(c)
	if err != nil {
		return nil, nil, err
	}
	rc := c.RenderContext()
	if !lp.Applies(rc) {
		return &render.Spec{}, nil, nil
	}
	spec := &render.Spec{Node: c.NodeName()}
	if err := lp.Render(rc, spec); err != nil {
		return nil, nil, fmt.Errorf("failed to render local proxy: %w", err)
	}
	spec.Sort()
	return spec, lp.Backends(rc), nil
}

func localProxyEnabled(c *phase.Context) bool {
	return c != nil && c.Cluster != nil && c.Cluster.ControlPlane.LocalProxyEnabled()
}

// managedPaths 是本 phase 拥有的文件。即使缺少上一次的期望状态快照，
// 也用它们做禁用后的清理。
func (p *Phase) managedPaths(c *phase.Context) []string {
	return []string{
		loadbalancer.LocalProxyConfigPath(c.RenderContext()),
		c.Paths.ManifestPath(constants.ComponentLocalProxy),
	}
}

func (p *Phase) hasManagedFiles(c *phase.Context) bool {
	return slices.ContainsFunc(p.managedPaths(c), fsutil.FileExists)
}

// remove 在集群已有稳定外部入口（externalEndpoints 非空）时
// 删除 worker 上遗留的 haproxy 文件。
func (p *Phase) remove(c *phase.Context) error {
	report := c.Reporter()
	old := &render.Spec{Node: c.NodeName()}
	if prev := c.PreviousSpec(); prev != nil {
		old = render.SelectComponent(prev, constants.ComponentLocalProxy)
	}
	for _, path := range p.managedPaths(c) {
		if !fsutil.FileExists(path) {
			continue
		}
		if _, ok := old.Find(path); !ok {
			old.Files = append(old.Files, render.File{
				Path: path, Component: constants.ComponentLocalProxy, Kind: render.KindOther,
			})
		}
	}
	changes := render.ComputeChanges(old, &render.Spec{Node: c.NodeName()})
	if len(changes) == 0 {
		report.Infof("local proxy is disabled and no files remain")
		return nil
	}
	_, err := render.ApplyChanges(changes, c.Paths, c.Clock(), report)
	if err != nil {
		return fmt.Errorf("failed to remove leftover local proxy files: %w", err)
	}
	report.Infof("local proxy disabled: removed %d leftover files", len(changes))
	return nil
}

// Check 报告本地代理的配置是否已经应用。
// 判据：
// 1. live 配置文件里的后端列表与 desired 一致；
// 2. desired 文件与 live 一致。
//
// haproxy 的 /stats 可达**不是**完成判据：haproxy 是由 kubelet 拉起的静态 Pod，
// 而本 phase 在 CanonicalOrder 里先于 kubelet——首次安装时它必然还没起来，
// 把可达当作“完成”会让每个 worker 的首次安装都以 Pending 收尾。就绪由 kubelet
// phase 在切换入口前等待（见 phase/kubelet 的 waitLocalProxyReady）；这里只把
// 探测结果写进调试日志供排障。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	host, ok := c.Self()
	if ok && host.IsMaster() {
		// master 上本地代理不适用，视为"已完成"（Applies 已经会跳过它）。
		return true, nil
	}
	if !localProxyEnabled(c) {
		return !p.hasManagedFiles(c), nil
	}
	spec, desiredBackends, err := p.desired(c)
	if err != nil {
		return false, err
	}
	if spec == nil || len(spec.Files) == 0 {
		return true, nil
	}
	if err := p.checkBackends(c, desiredBackends); err != nil {
		c.Reporter().Debugf("local proxy backend list does not match desired state: %v", err)
		return false, nil
	}
	drift, err := render.Drift(spec)
	if err != nil {
		return false, err
	}
	if len(drift) > 0 {
		return false, nil
	}
	if err := p.checkHealth(ctx); err != nil {
		c.Reporter().Debugf("local proxy process not ready yet (does not affect this phase; the kubelet phase will wait): %v", err)
	}
	return true, nil
}

// checkBackends 比较 live 后端列表与期望后端列表。
func (p *Phase) checkBackends(c *phase.Context, desired []loadbalancer.Backend) error {
	configPath := loadbalancer.LocalProxyConfigPath(c.RenderContext())
	content, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", configPath, err)
	}
	live := loadbalancer.LocalProxyBackendsFromConfig(string(content))
	if !loadbalancer.BackendsEqual(desired, live) {
		return fmt.Errorf("live=%v desired=%v", live, desired)
	}
	return nil
}

// checkHealth 探测本地代理的统计端点（诊断用）。
// 统计端点在独立的 stats 端口上；代理监听端口（= apiserver 端口）是转发给
// apiserver 的 TCP 入口，对它发 HTTP 请求只会被转给 TLS 的 apiserver（返回 400）。
func (p *Phase) checkHealth(ctx context.Context) error {
	port := loadbalancer.LocalProxyStatsPort
	if p.HTTP != nil {
		status, err := p.HTTP.Get(fmt.Sprintf("http://127.0.0.1:%d/stats", port))
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("http://127.0.0.1:%d/stats returned HTTP %d", port, status)
		}
		return nil
	}
	return controlplane.NewHTTPChecker().Check(ctx, controlplane.HealthCheck{
		Scheme:  "http",
		Address: fmt.Sprintf("127.0.0.1:%d", port),
		Path:    "/stats",
	})
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览将要写入/删除的本地代理文件。
func (p *Phase) DescribeDryRun(_ context.Context, c *phase.Context) ([]string, error) {
	host, ok := c.Self()
	if ok && host.IsMaster() {
		return []string{"this node is a master: kubelet/kcm/scheduler connect directly to the local apiserver; no local proxy is needed"}, nil
	}
	if !localProxyEnabled(c) {
		old := &render.Spec{Node: c.NodeName()}
		if prev := c.PreviousSpec(); prev != nil {
			old = render.SelectComponent(prev, constants.ComponentLocalProxy)
		}
		for _, path := range p.managedPaths(c) {
			if _, exists := old.Find(path); !exists && fsutil.FileExists(path) {
				old.Files = append(old.Files, render.File{Path: path, Component: constants.ComponentLocalProxy, Kind: render.KindOther})
			}
		}
		var lines []string
		for _, ch := range render.ComputeChanges(old, &render.Spec{Node: c.NodeName()}) {
			lines = append(lines, fmt.Sprintf("will delete %s", ch.File.Path))
		}
		if len(lines) == 0 {
			return []string{"local proxy is disabled and no files remain"}, nil
		}
		return lines, nil
	}
	spec, _, err := p.desired(c)
	if err != nil {
		return nil, err
	}
	if spec == nil || len(spec.Files) == 0 {
		return []string{"no local proxy files to apply"}, nil
	}
	var lines []string
	changes := render.ComputeChanges(render.OverlayLive(render.SelectComponents(c.PreviousSpec(), spec), spec), spec)
	if len(changes) == 0 {
		lines = append(lines, "local proxy configuration is up to date")
	}
	for _, ch := range changes {
		lines = append(lines, fmt.Sprintf("will write %s (%04o)", ch.File.Path, ch.File.Mode))
	}
	return append(lines, "haproxy is launched by kubelet as a static Pod; readiness is waited on by the kubelet phase"), nil
}

// Run 应用本节点的本地代理配置。
func (p *Phase) Run(_ context.Context, c *phase.Context) error {
	report := c.Reporter()
	host, _ := c.Self()
	if host != nil && host.IsMaster() {
		port := constants.APIServerPort
		if c.Cluster != nil {
			port = c.Cluster.APIServerPort()
		}
		report.Infof("this node is a master: kubelet/kcm/scheduler connect directly to 127.0.0.1:%d (local apiserver); no local proxy is needed", port)
		return nil
	}
	if !localProxyEnabled(c) {
		return p.remove(c)
	}
	spec, _, err := p.desired(c)
	if err != nil {
		return err
	}
	if spec == nil || len(spec.Files) == 0 {
		report.Infof("no local proxy files to apply")
		return nil
	}
	// 先看 live 是否已经等于 desired：相等就不写、不 reload。
	// 这条快速路径让 phase 在"上一次已经应用过"时是幂等的。
	if drift, err := render.Drift(spec); err != nil {
		return err
	} else if len(drift) == 0 {
		report.Infof("local proxy configuration is up to date; no reload needed")
		return nil
	}
	// 快照是整机共享的：先按本 phase 负责的组件过滤，否则会把别的组件的文件
	// （控制面清单、kubelet 配置……）判成"应删除"并真的删掉。
	changes := render.ComputeChanges(render.OverlayLive(render.SelectComponents(c.PreviousSpec(), spec), spec), spec)
	_, err = render.ApplyChanges(changes, c.Paths, c.Clock(), report)
	if err != nil {
		return fmt.Errorf("failed to apply local proxy configuration: %w", err)
	}
	report.Infof("local proxy configuration updated: manifest replaced; kubelet will recreate the haproxy pod")
	return nil
}
