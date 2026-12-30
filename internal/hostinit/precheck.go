package hostinit

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// Status 是单项预检的结论。
type Status string

// 预检结论。
const (
	// Pass 表示检查通过。
	Pass Status = "pass"
	// Warn 表示不阻塞安装，但需要用户确认。
	Warn Status = "warn"
	// Fail 表示必须先修复。
	Fail Status = "fail"
)

// Result 是单项预检的执行结果。
type Result struct {
	Name        string
	Status      Status
	Message     string
	Remediation string
}

// 预检项名称。
const (
	CheckPorts     = "ports"
	CheckKernel    = "kernel"
	CheckCgroup    = "cgroup"
	CheckContainer = "container"
	CheckCommands  = "commands"
)

// 预检阈值默认值。
const (
	// DefaultMinKernelMajor / DefaultMinKernelMinor 是最低内核版本。
	DefaultMinKernelMajor = 5
	DefaultMinKernelMinor = 4
	// DefaultStreamKernelMajor / DefaultStreamKernelMinor 是 RHEL/Rocky 8
	// 系列建议达到的内核版本（低于它只 Warn，因为 8 系列使用回移植内核）。
	DefaultStreamKernelMajor = 5
	DefaultStreamKernelMinor = 8
	// MinNFTablesKernelMajor / MinNFTablesKernelMinor 是 kube-proxy nftables
	// 模式的最小内核版本（上游要求 Linux 5.13+）。
	MinNFTablesKernelMajor = 5
	MinNFTablesKernelMinor = 13
)

// DefaultRequiredCommands 是 host init 依赖的命令。
var DefaultRequiredCommands = []string{"systemctl", "modprobe", "sysctl"}

// HasHooks 报告集群配置是否声明了任意钩子（preHostInit / postRuntime / postInstall）。
func HasHooks(cfg *clusterconfig.Cluster) bool {
	if cfg == nil {
		return false
	}
	hooks := cfg.Node.Hooks
	return len(hooks.PreHostInit) > 0 || len(hooks.PostRuntime) > 0 || len(hooks.PostInstall) > 0
}

// RequiredCommandsFor 返回本机 host-init/网络/钩子真正依赖的命令：
// 在 DefaultRequiredCommands 之上，worker 追加 iptables（bridge/portmap CNI 插件与
// kube-proxy 都会在宿主上调用它），配置了任意钩子时追加 sh（钩子经 `sh -c`
// 执行）。kube-proxy 是容器内进程（hostNetwork 但不挂宿主文件系统），其
// nftables 模式的 nft 依赖在镜像内，不要求宿主安装 nft。
// 极简气隙镜像经常缺这些命令，安装会"成功"到第一次 Pod sandbox / 第一个钩子才失败。
func RequiredCommandsFor(cfg *clusterconfig.Cluster, host *clusterconfig.Host) []string {
	out := append([]string(nil), DefaultRequiredCommands...)
	if cfg == nil {
		return out
	}
	if host != nil && host.IsWorker() {
		out = append(out, "iptables")
	}
	if HasHooks(cfg) {
		out = append(out, "sh")
	}
	return out
}

// PortSpec 描述一个需要保持空闲或放行的端口。
type PortSpec struct {
	Port      int
	Protocol  string
	Component string
	// Unit 是代表该端口的 kphase 托管 systemd unit。kube-proxy / kube-router
	// 等以 Pod 运行的组件由 kubelet.service 代表（Pod 是否运行以 kubelet
	// active 为前提）。为空表示不参与"自己占用端口"的豁免。
	Unit string
	// PodHosted 表示端口由该 unit 托管的 Pod（hostNetwork）监听，而不是
	// unit 自身进程直接绑定。这类端口即使代表 unit 处于 active 也不能证明
	// 占用者就是 kphase：kubelet active 时任何进程占着 179/10249 都应报冲突。
	PodHosted bool
}

// portCatalog 是端口清单的唯一目录：每条声明"什么角色/什么形态需要它"。
// DefaultPorts 与 PortsFor 都从这张表派生，避免两份字面量清单漂移
// （例如 etcd metrics 端口改一处漏一处）。
type portEntry struct {
	spec  PortSpec
	roles func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool
}

// portFor 返回该条目在给定配置下的生效端口。
// kube-apiserver 跟随 controlPlane.apiServer.port；其余端口固定。
func (e portEntry) portFor(cfg *clusterconfig.Cluster) int {
	switch e.spec.Component {
	case constants.ComponentAPIServer:
		return cfg.APIServerPort()
	default:
		return e.spec.Port
	}
}

// portCatalog 的顺序即附录 A 的展示顺序。
func portCatalog() []portEntry {
	return []portEntry{
		{PortSpec{Port: constants.APIServerPort, Protocol: "tcp", Component: constants.ComponentAPIServer, Unit: constants.ComponentAPIServer + ".service"},
			func(_ *clusterconfig.Cluster, host *clusterconfig.Host) bool { return host.IsMaster() }},
		{PortSpec{Port: constants.EtcdClientPort, Protocol: "tcp", Component: "etcd client", Unit: constants.ComponentEtcd + ".service"},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsMaster() && !cfg.ControlPlane.Etcd.IsExternal()
			}},
		{PortSpec{Port: constants.EtcdPeerPort, Protocol: "tcp", Component: "etcd peer", Unit: constants.ComponentEtcd + ".service"},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsMaster() && !cfg.ControlPlane.Etcd.IsExternal()
			}},
		{PortSpec{Port: constants.EtcdMetricsPort, Protocol: "tcp", Component: "etcd metrics/health", Unit: constants.ComponentEtcd + ".service"},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsMaster() && !cfg.ControlPlane.Etcd.IsExternal()
			}},
		{PortSpec{Port: constants.KubeletPort, Protocol: "tcp", Component: "kubelet", Unit: constants.ComponentKubelet + ".service"},
			func(_ *clusterconfig.Cluster, host *clusterconfig.Host) bool { return host.IsWorker() }},
		{PortSpec{Port: constants.KubeletHealthzPort, Protocol: "tcp", Component: "kubelet healthz", Unit: constants.ComponentKubelet + ".service"},
			func(_ *clusterconfig.Cluster, host *clusterconfig.Host) bool { return host.IsWorker() }},
		{PortSpec{Port: constants.KubeProxyMetricsPort, Protocol: "tcp", Component: constants.ComponentKubeProxy + " metrics", Unit: constants.ComponentKubelet + ".service", PodHosted: true},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				// 纯控制面 master 不安装 kubelet/容器运行时；kube-proxy 的
				// hostNetwork DaemonSet 不会在该节点落 Pod。只有 worker
				// （含 mixed master）才会真正监听这些端口。
				return host.IsWorker() && cfg.KubeProxyEnabled()
			}},
		{PortSpec{Port: constants.KubeProxyHealthzPort, Protocol: "tcp", Component: constants.ComponentKubeProxy + " healthz", Unit: constants.ComponentKubelet + ".service", PodHosted: true},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsWorker() && cfg.KubeProxyEnabled()
			}},
		{PortSpec{Port: constants.ControllerManagerPort, Protocol: "tcp", Component: "kube-controller-manager", Unit: constants.ComponentControllerManager + ".service"},
			func(_ *clusterconfig.Cluster, host *clusterconfig.Host) bool { return host.IsMaster() }},
		{PortSpec{Port: constants.SchedulerPort, Protocol: "tcp", Component: "kube-scheduler", Unit: constants.ComponentScheduler + ".service"},
			func(_ *clusterconfig.Cluster, host *clusterconfig.Host) bool { return host.IsMaster() }},
		{PortSpec{Port: constants.BGPPort, Protocol: "tcp", Component: "kube-router BGP", Unit: constants.ComponentKubelet + ".service", PodHosted: true},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsWorker() && runRouter(cfg)
			}},
		{PortSpec{Port: constants.KubeRouterHealthzPort, Protocol: "tcp", Component: "kube-router healthz", Unit: constants.ComponentKubelet + ".service", PodHosted: true},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsWorker() && cfg.KubeRouterEnabled()
			}},
		// IP 协议 4（IPIP）不是 socket 端口，用 Port=0、Protocol="ipip" 表示，
		// 端口检查会跳过它。
		{PortSpec{Port: 0, Protocol: "ipip", Component: "kube-router overlay (IP protocol 4)"},
			func(cfg *clusterconfig.Cluster, host *clusterconfig.Host) bool {
				return host.IsWorker() && overlayEnabled(cfg)
			}},
	}
}

// runRouter 报告 kube-router 是否运行路由转发。
func runRouter(cfg *clusterconfig.Cluster) bool {
	return cfg.KubeRouterEnabled() && (cfg.Cluster.Network.KubeRouter.RunRouter == nil || *cfg.Cluster.Network.KubeRouter.RunRouter)
}

// overlayEnabled 报告是否启用 IPIP overlay。
func overlayEnabled(cfg *clusterconfig.Cluster) bool {
	return cfg.KubeRouterEnabled() && (cfg.Cluster.Network.KubeRouter.EnableOverlay == nil || *cfg.Cluster.Network.KubeRouter.EnableOverlay)
}

// DefaultPorts 返回附录 A 的完整端口清单（全部角色并集）。
func DefaultPorts() []PortSpec {
	out := make([]PortSpec, 0, len(portCatalog()))
	for _, e := range portCatalog() {
		out = append(out, e.spec)
	}
	return out
}

// PortsFor 返回本节点角色实际会用到的端口。
// 不做全集群并集检查：worker 上的 etcd/BGP 端口是否有别的进程占用，
// 与它能否加入集群无关；过度检查只会制造误报。
func PortsFor(cfg *clusterconfig.Cluster, host *clusterconfig.Host) []PortSpec {
	if cfg == nil || host == nil {
		return DefaultPorts()
	}
	out := make([]PortSpec, 0, 8)
	for _, e := range portCatalog() {
		if e.roles(cfg, host) {
			spec := e.spec
			spec.Port = e.portFor(cfg)
			out = append(out, spec)
		}
	}
	return out
}

// PortChecker 检查端口是否被占用，可注入以便替换实现。
type PortChecker interface {
	// Free 报告本机是否没有进程监听该端口。
	Free(ctx context.Context, protocol string, port int) (bool, error)
}

// hostPortChecker 是 PortChecker 的真实主机实现。
type hostPortChecker struct{}

// NewPortChecker 返回检查真实主机的 PortChecker。
func NewPortChecker() PortChecker { return hostPortChecker{} }

// Free 通过尝试 bind 判断端口是否空闲。
func (hostPortChecker) Free(ctx context.Context, protocol string, port int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	switch strings.ToLower(protocol) {
	case "tcp", "":
		ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return false, nil
			}
			return false, err
		}
		return true, ln.Close()
	case "udp":
		pc, err := net.ListenPacket("udp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return false, nil
			}
			return false, err
		}
		return true, pc.Close()
	default:
		// 非 socket 协议（如 IPIP）没有端口占用概念。
		return true, nil
	}
}

// CommandLookup 查询命令是否存在，可注入以便替换实现。
type CommandLookup interface {
	LookPath(name string) (string, error)
}

// hostCommandLookup 是基于 PATH 的真实实现。
type hostCommandLookup struct{}

// NewCommandLookup 返回基于 PATH 的 CommandLookup。
func NewCommandLookup() CommandLookup { return hostCommandLookup{} }

// LookPath 在 PATH 中查找命令。
func (hostCommandLookup) LookPath(name string) (string, error) { return exec.LookPath(name) }

// PreflightOptions 是预检的输入。零值字段会使用上面定义的默认阈值与真实实现。
type PreflightOptions struct {
	// Facts 是主机事实（必填）。
	Facts *Facts
	// Ports 是需要检查的端口（默认附录 A）。
	Ports []PortSpec
	// ActiveUnit 报告 kphase 托管的 systemd unit 是否处于 active。端口被
	// 占用时，如果占用者对应的 unit 仍 active（例如中断的 init/join 留下
	// 的 etcd、apiserver、kubelet），说明是上一轮自己启动的服务，只给告警；
	// nil 时不豁免任何端口。
	ActiveUnit func(ctx context.Context, unit string) (bool, error)
	// RequiredCommands 是必须存在的命令。
	RequiredCommands []string
	// KubeProxyMode 是 cluster.network.kubeProxy.mode；nftables 模式会额外校验内核。
	KubeProxyMode string
	// AllowCgroupV1 允许 cgroup v1 继续（仅 Kubernetes < 1.35）。
	// 1.35 起 kubelet 默认 failCgroupV1=true，v1 节点上 kubelet 不会启动，
	// 因此默认必须 Fail；只有明确使用旧版本时才允许降级为 Warn。
	AllowCgroupV1 bool

	// 注入点。
	PortChecker   PortChecker
	CommandLookup CommandLookup
}

// checkSpec 是预检项的唯一定义：名称、修复建议与执行函数。
type checkSpec struct {
	name    string
	failure string
	run     func(*PreflightOptions, context.Context) Result
}

// remediations 是每项检查的修复建议；表与检查函数分开，避免 check 函数
// 经 result 反向依赖这张表。
var remediations = map[string]string{
	CheckPorts:     "Stop the process using the port, or change the port and install again",
	CheckKernel:    "Upgrade the kernel (minimum 5.4; kube-proxy nftables mode requires 5.13+; for RHEL/Rocky 8, verify the backported features)",
	CheckCgroup:    "Add systemd.unified_cgroup_hierarchy=1 to /etc/default/grub and reboot",
	CheckContainer: "Install on a physical host or VM; do not run host init in a container",
	CheckCommands:  "Install the packages that provide the missing commands",
}

// preflightChecks 是声明顺序即执行顺序的唯一表；RunPreflight 从它派生，
// 不会再出现“表里有一项、调用里漏一项”的情况。
var preflightChecks = []checkSpec{
	{CheckPorts, remediations[CheckPorts], (*PreflightOptions).checkPorts},
	{CheckKernel, remediations[CheckKernel], func(o *PreflightOptions, _ context.Context) Result { return o.checkKernel() }},
	{CheckCgroup, remediations[CheckCgroup], func(o *PreflightOptions, _ context.Context) Result { return o.checkCgroup() }},
	{CheckContainer, remediations[CheckContainer], func(o *PreflightOptions, _ context.Context) Result { return o.checkContainer() }},
	{CheckCommands, remediations[CheckCommands], func(o *PreflightOptions, _ context.Context) Result { return o.checkCommands() }},
}

// RunPreflight 执行全部预检，返回与 preflightChecks 顺序一致的结果。
// Facts 为空时所有检查都返回 Fail（宁可阻塞，也不要带着未知状态继续安装）。
func RunPreflight(ctx context.Context, opts *PreflightOptions) []Result {
	if opts == nil || opts.Facts == nil {
		results := make([]Result, 0, len(preflightChecks))
		for _, c := range preflightChecks {
			results = append(results, Result{
				Name: c.name, Status: Fail, Message: "missing host facts", Remediation: c.failure,
			})
		}
		return results
	}
	o := opts.withDefaults()
	results := make([]Result, 0, len(preflightChecks))
	for _, c := range preflightChecks {
		results = append(results, c.run(o, ctx))
	}
	return results
}

// Summarize 汇总失败与警告数量。
func Summarize(results []Result) (failed int, warned int) {
	for _, r := range results {
		switch r.Status {
		case Fail:
			failed++
		case Warn:
			warned++
		}
	}
	return failed, warned
}

// withDefaults 返回补齐默认值的副本（不修改调用方对象）。
func (o *PreflightOptions) withDefaults() *PreflightOptions {
	out := *o
	if len(out.Ports) == 0 {
		out.Ports = DefaultPorts()
	}
	if len(out.RequiredCommands) == 0 {
		out.RequiredCommands = append([]string{}, DefaultRequiredCommands...)
	}
	if out.PortChecker == nil {
		out.PortChecker = NewPortChecker()
	}
	if out.CommandLookup == nil {
		out.CommandLookup = NewCommandLookup()
	}
	return &out
}

// result 构造结果，并在非 Pass 时带上声明的修复建议。
func result(name string, status Status, message string) Result {
	r := Result{Name: name, Status: status, Message: message}
	if status != Pass {
		r.Remediation = remediations[name]
	}
	return r
}

// checkPorts 检查附录 A 的端口是否空闲。
