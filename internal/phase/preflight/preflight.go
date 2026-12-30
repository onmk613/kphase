package preflight

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `preflight` phase 的名称。
const PhaseName = "preflight"

func init() { phase.MustRegister(&Phase{}) }

// Phase 执行预检。
type Phase struct {
	// preflight 只读主机，没有需要回滚的变更。
	// PortChecker 与 CommandLookup 是可注入的接缝。
	PortChecker   hostinit.PortChecker
	CommandLookup hostinit.CommandLookup
	// UnitActive 报告 kphase 托管 unit 是否 active；为 nil 时查询本机 systemd。
	UnitActive func(ctx context.Context, unit string) (bool, error)
	// Facts 缓存已采集的主机信息：Run/DescribeDryRun 可能连续调用，
	// 一次采集即可。零值表示尚未采集。
	Facts *hostinit.Facts
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否应执行预检：所有节点都执行。
func (p *Phase) Applies(c *phase.Context) bool { return c.Cluster != nil }

// Check 恒为 false：主机状态随时可能变化，preflight 必须每次重跑。
func (p *Phase) Check(context.Context, *phase.Context) (bool, error) { return false, nil }

// AlwaysPending 告诉 runner：Check=false 是设计，不是“执行后未收敛”。
func (p *Phase) AlwaysPending() bool { return true }

// DescribeDryRun 让 `init --dry-run` 真正得到预检结果。
// preflight 只读主机，因此 dry-run 下可以完整执行全部检查并把结论打印出来。
// Runner 在 dry-run 下不调用 Run，预览只走本方法。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	facts, err := p.collect(ctx, c)
	if err != nil {
		return nil, err
	}
	results := hostinit.RunPreflight(ctx, p.options(c, facts))
	failed, warned := hostinit.Summarize(results)
	lines := make([]string, 0, len(results)+1)
	for _, r := range results {
		msg := r.Message
		if msg == "" {
			msg = r.Name
		}
		lines = append(lines, fmt.Sprintf("[%s] %s: %s", r.Status, r.Name, msg))
	}
	switch {
	case failed > 0:
		lines = append(lines, fmt.Sprintf("preflight will fail: %d checks failed, %d warnings (fix them and rerun)", failed, warned))
	case warned > 0:
		lines = append(lines, fmt.Sprintf("preflight will pass with %d warnings", warned))
	default:
		lines = append(lines, fmt.Sprintf("preflight will pass (%d checks)", len(results)))
	}
	return lines, nil
}

// Run 采集主机信息并执行全部检查。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	facts, err := p.collect(ctx, c)
	if err != nil {
		return err
	}
	report := c.Reporter()

	opts := p.options(c, facts)
	results := hostinit.RunPreflight(ctx, opts)
	failed, warned := hostinit.Summarize(results)

	for _, r := range results {
		msg := r.Message
		if msg == "" {
			msg = r.Name
		}
		switch r.Status {
		case hostinit.Fail:
			report.Errorf("%s: %s%s", r.Name, msg, remediation(r))
		case hostinit.Warn:
			report.Warnf("%s: %s", r.Name, msg)
		default:
			report.Debugf("%s: %s", r.Name, msg)
		}
	}
	if failed > 0 {
		return fmt.Errorf("preflight failed: %d checks failed, %d warnings (fix them and rerun)", failed, warned)
	}
	if warned > 0 {
		report.Warnf("preflight passed with %d warnings", warned)
	} else {
		report.Result(true, "preflight passed (%d checks)", len(results))
	}
	return nil
}

// collect 返回缓存的主机信息；没有缓存时现场采集。
func (p *Phase) collect(ctx context.Context, c *phase.Context) (*hostinit.Facts, error) {
	if p.Facts != nil {
		return p.Facts, nil
	}
	facts, err := hostinit.Collect(ctx, hostinit.NewCollector())
	if err != nil {
		return nil, fmt.Errorf("failed to collect host information: %w", err)
	}
	p.Facts = facts
	c.Reporter().Debugf("host info: %s %s, kernel %s, cgroup %s, %d CPUs, %s memory",
		facts.OSName, facts.OSVersion, facts.KernelVersion, facts.CgroupVersion,
		facts.CPUs, hostinit.FormatBytes(facts.MemoryBytes))
	return facts, nil
}

// options 根据集群配置构造预检参数。
func (p *Phase) options(c *phase.Context, facts *hostinit.Facts) *hostinit.PreflightOptions {
	opts := &hostinit.PreflightOptions{
		Facts:            facts,
		Ports:            hostinit.PortsFor(c.Cluster, c.Host),
		PortChecker:      p.PortChecker,
		CommandLookup:    p.CommandLookup,
		AllowCgroupV1:    kubernetesMinor(c) < 35,
		RequiredCommands: requiredCommands(c),
	}
	// 只有 kphase 托管过的本机（已安装，或上一轮 init/join 留下了未完成
	// 安装记录）才可能把"端口被占用"归因于 kphase 自己启动的 unit。否则
	// 同名 unit 可能属于 kubeadm 等其它发行版，豁免会放行错误的主机。
	if c != nil && c.Paths != (constants.Paths{}) &&
		(fsutil.FileExists(c.Paths.NodeConfig()) || fsutil.FileExists(c.Paths.InstallIntent())) {
		opts.ActiveUnit = p.unitActive
	}
	if c.Cluster != nil {
		if c.Cluster.KubeProxyEnabled() {
			opts.KubeProxyMode = c.Cluster.Cluster.Network.KubeProxy.Mode
		}
	}
	return opts
}

// unitActive 查询托管 unit 是否 active；测试可注入 UnitActive。
func (p *Phase) unitActive(ctx context.Context, unit string) (bool, error) {
	if p.UnitActive != nil {
		return p.UnitActive(ctx, unit)
	}
	return systemd.DefaultManager().IsActive(ctx, unit)
}

// remediation 渲染失败检查项的修复提示。
func remediation(r hostinit.Result) string {
	if r.Remediation == "" {
		return ""
	}
	return " (" + r.Remediation + ")"
}

// kubernetesMinor 从生效 BOM 的 Kubernetes 版本解析 minor 号。
// 解析失败按 0 处理：宁可把 cgroup v1 判成不允许（fail closed），
// 也不要放过一个 kubelet 根本起不来的节点。
func kubernetesMinor(c *phase.Context) int {
	if c == nil || c.BOM == nil {
		return 0
	}
	raw := strings.TrimPrefix(strings.TrimSpace(c.BOM.Kubernetes), "v")
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return 0
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0
	}
	return minor
}

// requiredCommands 返回本机 host-init/网络真正依赖的命令。
// bridge/portmap CNI 插件与 kube-proxy 都会在宿主上调用 iptables；
// 极简气隙镜像经常没有它，安装会“成功”到第一次 Pod sandbox 才失败。
func requiredCommands(c *phase.Context) []string {
	if c == nil {
		return append([]string(nil), hostinit.DefaultRequiredCommands...)
	}
	// 唯一实现在 hostinit：worker 的 iptables、nftables 模式的 nft、钩子依赖的 sh。
	host, _ := c.Self()
	return hostinit.RequiredCommandsFor(c.Cluster, host)
}
