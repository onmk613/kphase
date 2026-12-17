package etcd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/constants"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	kubeletpkg "github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// PhaseName 是 `etcd` phase 的名称。
const PhaseName = "etcd"

// restartMarkerName 是“etcd unit 已写、尚未成功重启”的标记名。
const restartMarkerName = "etcd"

// 默认等待参数：etcd 首次启动要建 WAL 与 snapshot；learner 追平取决于数据量。
const (
	// DefaultTimeout 是等待本机健康与 learner 追平的上限。
	DefaultTimeout = 5 * time.Minute
	// DefaultPollInterval 是两次探测之间的间隔。
	DefaultPollInterval = 2 * time.Second
)

// mode 是 etcd phase 的子行为。
type mode string

// 子行为。
const (
	// modeAuto 按节点身份选择 init 或 join（注册给 `etcd` phase）。
	modeAuto mode = "auto"
	// modeInit 初始化本机 etcd 成员。
	modeInit mode = "init"
	// modeJoin 以 learner 身份加入并 promote。
	modeJoin mode = "join"
)

func init() { phase.MustRegister(&Phase{runMode: modeAuto}) }

// Phase 执行本机 etcd 的 init/join。
type Phase struct {
	// runMode 是子行为；空值等同 modeAuto。
	runMode mode
	// ProviderFactory 构造 etcd 形态判定；nil 时按集群配置构造。
	ProviderFactory func(c *phase.Context) (etcdapi.Provider, error)
	// ClientFactory 构造 etcd 客户端；nil 时按集群配置构造。
	ClientFactory func(c *phase.Context) (etcdapi.API, error)
	// Services 执行 systemd 动作；nil 使用当前平台的默认实现。
	Services etcdapi.ServiceManager
	// Local 执行数据目录/清单的文件操作；nil 使用当前平台的默认实现。
	Local etcdapi.LocalOps
	// InstallBinary 从离线物料安装宿主二进制（systemd unit 模式需要），返回是否有
	// 二进制被真的替换；nil 使用 internal/kubelet 的通用安装器。
	InstallBinary func(ctx context.Context, c *phase.Context, component string) (bool, error)
	// WaitKnobs 统一等待循环的超时/间隔/睡眠/时钟注入（见 phase.WaitKnobs）。
	// 注入的时钟让轮询节奏由调用方控制。
	phase.WaitKnobs
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本机在所选子行为下是否有事可做。
func (p *Phase) Applies(c *phase.Context) bool {
	prov, err := p.provider(c)
	if err != nil {
		return false
	}
	return prov.Local().Member
}

// Check 报告本 phase 是否已经应用。
// 判据（幂等）：
//
//	init/join：本机成员存在 + 本机 endpoint 健康 +（join）已 promote；
//
// 数据目录还没初始化时，额外要求渲染文件（含
// --initial-cluster-state）与期望一致——这是 etcd 首次启动的判据。
func (p *Phase) Check(ctx context.Context, c *phase.Context) (bool, error) {
	prov, err := p.provider(c)
	if err != nil {
		return false, err
	}
	local := prov.Local()
	if !local.Member {
		return true, nil
	}
	if pending := phase.HasPendingRestart(c, restartMarkerName); pending {
		c.Reporter().Debugf("etcd 有待完成的重启，需要重跑")
		return false, nil
	}
	if patchUpgrade(c) {
		c.Reporter().Debugf("release 变化（%s → %s）：etcd 二进制已变化，需要重启以加载新二进制", c.PreviousRelease, c.Release)
		return false, nil
	}
	// 正常 bundle load 的物料带逐文件 sha256；同 release 重新打包或安装的
	// etcd 二进制被替换时，Check 不能只看“文件存在/服务健康”。
	if meta, err := artifact.LoadMetaOptional(c.Paths.ArtifactDir(c.Release)); err == nil && meta != nil {
		inst := &kubeletpkg.BinaryInstaller{Paths: c.Paths, Release: c.Release, BOM: c.BOM}
		if ok, err := inst.Verify(ctx, constants.ComponentEtcd); err != nil || !ok {
			c.Reporter().Debugf("etcd 二进制与物料不一致，需要重装")
			return false, nil
		}
	}
	// 首次 init/join 时 unit 还不存在。此时不必连 etcd：数据目录未初始化、
	// etcd 也没启动，Members 只会打一轮连接失败日志再超时。
	if !p.dataInitialized(prov) {
		if _, err := os.Stat(p.localArtifactPath(c)); errors.Is(err, fs.ErrNotExist) {
			c.Reporter().Debugf("本机 etcd unit 尚未写入，需要执行 etcd phase")
			return false, nil
		}
	}
	cli, err := p.client(c, prov)
	if err != nil {
		return false, err
	}
	defer cli.Close()
	members, err := cli.Members(ctx)
	if err != nil {
		c.Reporter().Debugf("etcd 还未就绪：%v", err)
		return false, nil
	}
	member, ok, err := etcdapi.FindMember(members, local.Name, local.PeerURLs)
	if err != nil {
		// 同名成员的 peer URL 与本机不一致：必须先移除旧成员，否则 join 永远失败。
		return false, err
	}
	if !ok {
		return false, nil
	}
	if p.mode(c) == modeJoin && member.IsLearner {
		c.Reporter().Debugf("本机还是 learner，等待追平后 promote")
		return false, nil
	}
	st, err := cli.Status(ctx, local.ClientURL)
	if err != nil || !st.Healthy {
		c.Reporter().Debugf("本机 etcd endpoint %s 还不健康：%v", local.ClientURL, err)
		return false, nil
	}
	initialized := p.dataInitialized(prov)
	if initialized {
		// 数据目录已初始化后 etcd 不再读取 --initial-cluster*：这两行由加入
		// 时的成员列表决定，不能因为集群扩容就判成漂移。但 unit 里的其它 flag
		// （quota、snapshot-count、listen URLs、extraArgs）仍然必须与期望一致，
		// 否则 node repair 会静默跳过配置变更。
		if disabled, err := p.unitEnabled(ctx, local.ServiceName); err != nil {
			return false, err
		} else if !disabled {
			c.Reporter().Debugf("%s 未设置开机自启，需要重跑", local.ServiceName)
			return false, nil
		}
	}
	_, expected, err := p.expectedArtifact(ctx, c, prov, cli)
	if err != nil {
		return false, err
	}
	live, err := os.ReadFile(p.localArtifactPath(c))
	if err != nil {
		return false, nil
	}
	if !etcdArtifactMatches(live, expected, initialized) {
		c.Reporter().Debugf("本机 etcd 文件与期望不一致（%s），需要重写", p.localArtifactPath(c))
		return false, nil
	}
	return true, nil
}

// unitEnabled 查询 etcd.service 是否开机自启；注入的 ServiceManager 不实现
// EnabledChecker 时返回 true（不把“无法查询”当成漂移）。
func (p *Phase) unitEnabled(ctx context.Context, unit string) (bool, error) {
	if ec, ok := p.services().(interface {
		IsEnabled(context.Context, string) (bool, error)
	}); ok {
		return ec.IsEnabled(ctx, unit)
	}
	return true, nil
}

// etcdArtifactMatches 比较 live 与期望的 etcd 文件。
// initialized=true 时忽略 --initial-cluster 与 --initial-cluster-state：
// etcd 在 WAL 存在后不再使用它们，而它们的值会随成员变化（join 写入当时的真实
// 成员表，离线渲染写配置里的全量成员）。按 token 而不是按整行剔除：render 把每个
// flag 渲染成带引号的独立 token（"--initial-cluster=…"），多个 flag 也可能同行。
// 实现放在 internal/etcd，供 status / node repair --diff 使用同一套判据。
func etcdArtifactMatches(live, expected []byte, initialized bool) bool {
	return etcdapi.ArtifactMatches(live, expected, initialized)
}

// DescribeDryRun 实现 phase.DryRunDescriber：只读预览本机 etcd 将要做什么。
// join 模式会只读地查询一次成员表，说明“将以 learner 加入”还是“已是成员”；
// 集群不可达时只预览本机部分，不让 dry-run 失败。
func (p *Phase) DescribeDryRun(ctx context.Context, c *phase.Context) ([]string, error) {
	prov, err := p.provider(c)
	if err != nil {
		return nil, err
	}
	local := prov.Local()
	if !local.Member {
		return []string{"本机不运行 etcd 成员，无需变更"}, nil
	}
	lines := []string{
		fmt.Sprintf("将安装 etcd 二进制（release %s）", c.Release),
		fmt.Sprintf("将准备数据目录 %s（0700）并写入 %s", local.DataDir, p.localArtifactPath(c)),
		fmt.Sprintf("将设置 %s 开机自启并启动（unit 或二进制变化时为 restart）", local.ServiceName),
	}
	if p.mode(c) != modeJoin {
		lines = append(lines, "init：不做成员变更，等待本机 endpoint 健康")
		return lines, nil
	}
	cli, err := p.client(c, prov)
	if err != nil {
		return append(lines, "join：当前无法连接 etcd 集群，无法预览成员变更（只读查询）"), nil
	}
	defer cli.Close()
	members, err := cli.Members(ctx)
	if err != nil {
		return append(lines, "join：当前无法读取 etcd 成员表，无法预览成员变更（只读查询）"), nil
	}
	member, ok, err := etcdapi.FindMember(members, local.Name, local.PeerURLs)
	switch {
	case err != nil:
		lines = append(lines, "join："+err.Error())
	case ok && !member.IsLearner:
		lines = append(lines, fmt.Sprintf("join：成员 %s（id %x）已是投票成员，只做启动与健康检查", local.Name, member.ID))
	case ok:
		lines = append(lines, fmt.Sprintf("join：learner %s（id %x）已存在，等待追平后 promote", local.Name, member.ID))
	default:
		lines = append(lines, fmt.Sprintf("join：将以 learner 身份加入集群（peer %v），追平后 promote", local.PeerURLs))
	}
	return lines, nil
}

// Run 执行选定的子行为。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	prov, err := p.provider(c)
	if err != nil {
		return err
	}
	switch p.mode(c) {
	case modeJoin:
		return p.runJoin(ctx, c, prov)
	default:
		return p.runInit(ctx, c, prov)
	}
}

// runInit 启动本机 etcd 并等待健康；init 节点不做任何成员变更。
func (p *Phase) runInit(ctx context.Context, c *phase.Context, prov etcdapi.Provider) error {
	local := prov.Local()
	if !local.Member {
		return fmt.Errorf("本机 %q 不运行 etcd 成员（%s）：本地 etcd 需要 master 角色；外部 etcd 由用户管理，请用 etcdctl", local.Name, prov.Form())
	}
	cli, err := p.client(c, prov)
	if err != nil {
		return err
	}
	defer cli.Close()
	file, content, err := p.expectedArtifact(ctx, c, prov, cli)
	if err != nil {
		return err
	}
	if err := p.startLocal(ctx, c, prov, file, content); err != nil {
		return err
	}
	if err := p.waitHealthyLocal(ctx, c, prov, cli); err != nil {
		return err
	}
	if err := phase.ClearRestartMarker(c, restartMarkerName); err != nil {
		return err
	}
	members, err := cli.Members(ctx)
	if err != nil {
		c.Reporter().Warnf("读取成员列表失败（%v）：etcd 已就绪，成员变更由各节点的 join 完成", err)
		return nil
	}
	switch {
	case len(members) <= 1:
		c.Reporter().Infof("单节点 etcd（成员 %s）：无需成员操作", local.Name)
	default:
		c.Reporter().Infof("集群已有 %d 个成员：init 只负责启动本机成员，其他成员由各自节点的 etcd join 加入", len(members))
	}
	return nil
}

// ---- 依赖 ----
// mode 解析要执行的子行为。
func (p *Phase) mode(c *phase.Context) mode {
	if p.runMode != "" && p.runMode != modeAuto {
		return p.runMode
	}
	// auto：负责初始化 etcd 集群的主机做 init（本地 etcd 是 init master，
	// 本地 etcd 只有 init master），其余节点做 join。
	if c != nil && c.IsInitNode {
		return modeInit
	}
	return modeJoin
}

// provider 返回本机 etcd 的形态。
func (p *Phase) provider(c *phase.Context) (etcdapi.Provider, error) {
	if p.ProviderFactory != nil {
		return p.ProviderFactory(c)
	}
	if c == nil || c.Cluster == nil {
		return nil, errors.New("etcd phase 需要集群配置（cluster.yaml）")
	}
	host, _ := c.Self()
	return etcdapi.NewProvider(c.Cluster, host, c.Paths, c.NodeName())
}

// client 返回用于集群级操作的 etcd 客户端。
//
// init 与 join 的端点视角不同：
//   - init：本机就是集群的第一个成员，必须把本机 endpoint 放进列表，否则列表里
//     只剩尚未 join 的其它 master，成员列表/健康检查必然等到超时；
//   - join：本机 etcd 还没启动，成员操作应排除本机，避免把不可达的本机 endpoint
//     放进 clientv3 的负载均衡列表、拖慢其它成员的故障转移。
func (p *Phase) client(c *phase.Context, prov etcdapi.Provider) (etcdapi.API, error) {
	if p.ClientFactory != nil {
		return p.ClientFactory(c)
	}
	cfg, err := p.clientConfig(c, prov)
	if err != nil {
		return nil, err
	}
	cfg.Report = c.Reporter()
	cfg.Now = p.ResolveClock(c)
	return etcdapi.New(cfg)
}

// clientConfig 按 phase 模式选择 etcd 端点：init 用包含本机的 ClientConfig，
// 其余（join/repair）用排除本机的 MemberConfig。
func (p *Phase) clientConfig(c *phase.Context, prov etcdapi.Provider) (etcdapi.Config, error) {
	if p.mode(c) == modeInit {
		return prov.ClientConfig()
	}
	return prov.MemberConfig()
}

func (p *Phase) services() etcdapi.ServiceManager {
	if p.Services != nil {
		return p.Services
	}
	return etcdapi.DefaultServiceManager()
}

func (p *Phase) local() etcdapi.LocalOps {
	if p.Local != nil {
		return p.Local
	}
	return etcdapi.DefaultLocalOps()
}

// pollOptions 把注入的等待参数解析成 Poll 选项（默认值在此收敛）。
func (p *Phase) pollOptions(c *phase.Context) phase.PollOptions {
	return p.PollOptions(c, DefaultTimeout, DefaultPollInterval)
}

// now 返回生效时钟的当前时间（journal 时间戳与渲染用）。
func (p *Phase) now(c *phase.Context) time.Time {
	return p.ResolveClock(c)()
}

// spec 渲染（或返回注入的）desired 状态。
func (p *Phase) spec(c *phase.Context) (*render.Spec, error) {
	return p.render(c.RenderContext())
}

// render 渲染 desired。
func (p *Phase) render(rc *render.Context) (*render.Spec, error) {
	spec, err := render.Render(rc, render.DefaultBuilders()...)
	if err != nil {
		return nil, fmt.Errorf("渲染本机 etcd desired 失败：%w", err)
	}
	return spec, nil
}

// ---- 本机文件 ----
// localArtifactPath 返回本机 etcd 的 systemd unit 路径。
func (p *Phase) localArtifactPath(c *phase.Context) string {
	return c.Paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName)
}

// localArtifact 返回本机 etcd 的渲染文件。
// 优先取渲染结果里的 etcd.service（etcd-member builder 渲染），没有时用
// profile 的 flags 模板现场拼 unit。
func (p *Phase) localArtifact(c *phase.Context) (render.File, error) {
	spec, err := p.spec(c)
	if err != nil {
		return render.File{}, err
	}
	path := p.localArtifactPath(c)
	f, ok := spec.Find(path)
	if !ok {
		return render.File{}, fmt.Errorf("渲染结果里没有 %s：etcd-member builder 应为本节点渲染 etcd.service", path)
	}
	return f, nil
}

// expectedArtifact 返回本机 etcd 文件应有的内容。
// join 模式会覆盖 --initial-cluster 与 --initial-cluster-state：
// etcd 在 existing 状态下会比对 --initial-cluster 的条目数与集群实际成员数
// 因此必须写入“此刻真实的成员列表”，而不是离线渲染时的全量列表。
func (p *Phase) expectedArtifact(ctx context.Context, c *phase.Context, prov etcdapi.Provider, cli etcdapi.API) (render.File, []byte, error) {
	if p.mode(c) != modeJoin || p.dataInitialized(prov) {
		// 非 join，或数据目录已初始化（WAL 存在）时 etcd 不校验
		// --initial-cluster*：保留渲染结果原样，避免与 control-plane phase
		// 争抢文件内容。
		file, err := p.localArtifact(c)
		if err != nil {
			return render.File{}, nil, err
		}
		return file, file.Content, nil
	}
	if cli == nil {
		// 上层没有客户端时：临时建一个，用完即关，不泄漏连接。
		var err error
		cli, err = p.client(c, prov)
		if err != nil {
			return render.File{}, nil, err
		}
		defer cli.Close()
	}
	initialCluster, err := p.initialCluster(ctx, cli, prov)
	if err != nil {
		return render.File{}, nil, err
	}
	if len(initialCluster) == 0 {
		return render.File{}, nil, errors.New("etcd: --initial-cluster 列表为空：先确认集群成员（`etcdctl member list`）")
	}
	// 走同一套 builders，只覆盖结构化 flags；这样 unit 的描述、ExtraArgs
	// 与 control-plane 渲染完全一致，也不会出现第二份 unit 渲染逻辑。
	// 显式注入 Render hook 时同样只消费这两个结构化字段——没有"先渲染、
	// 再改写文本"的第二条路径。
	rc := c.RenderContext()
	rc.EtcdInitialCluster = initialCluster
	rc.EtcdInitialClusterState = "existing"
	spec, err := p.render(rc)
	if err != nil {
		return render.File{}, nil, err
	}
	file, ok := spec.Find(p.localArtifactPath(c))
	if !ok {
		return render.File{}, nil, fmt.Errorf("渲染结果里没有 %s", p.localArtifactPath(c))
	}
	if !strings.Contains(string(file.Content), "--initial-cluster="+strings.Join(initialCluster, ",")) {
		return render.File{}, nil, fmt.Errorf("渲染结果里没有期望的 --initial-cluster：确认 profile 的 etcd.flags 模板")
	}
	if !strings.Contains(string(file.Content), "--initial-cluster-state=existing") {
		return render.File{}, nil, fmt.Errorf("渲染结果里没有 --initial-cluster-state=existing：确认 profile 的 etcd.flags 模板")
	}
	return file, file.Content, nil
}

// initialCluster 从集群实际成员生成 --initial-cluster。
func (p *Phase) initialCluster(ctx context.Context, cli etcdapi.API, prov etcdapi.Provider) ([]string, error) {
	local := prov.Local()
	members, err := cli.Members(ctx)
	if err != nil {
		return nil, err
	}
	peerURL := ""
	if len(local.PeerURLs) > 0 {
		peerURL = local.PeerURLs[0]
	}
	return etcdapi.InitialCluster(members, local.Name, peerURL)
}

// applyLocal 写入本机 etcd 文件（原子替换 + 备份）。
// render.Apply 通过 fsutil.WriteFileAtomic 写盘：临时文件与目标同目录、以 "."
// 开头，正常落在 systemd unit 的目录里，因此这里可以安全地复用同一个原子写实现。
func (p *Phase) applyLocal(c *phase.Context, file render.File, content []byte) error {
	out := file
	out.Content = content
	_, err := render.Apply([]render.FileChange{{File: out, Kind: render.ChangeAdded}}, render.ApplyOptions{
		BackupDir: c.Paths.Backup(),
		Timestamp: fsutil.Timestamp(p.now(c)),
		Reporter:  c.Reporter(),
	})
	if err != nil {
		return fmt.Errorf("写入 %s 失败：%w", out.Path, err)
	}
	return nil
}

// patchUpgrade 报告本次是否为 release 变化：二进制随 release 变了，unit 可能一字未变。
func patchUpgrade(c *phase.Context) bool {
	return c != nil && c.PreviousRelease != "" && c.PreviousRelease != c.Release
}

// installBinary 安装 etcd 宿主二进制，报告是否有文件被真的替换。
func (p *Phase) installBinary(ctx context.Context, c *phase.Context) (bool, error) {
	if p.InstallBinary != nil {
		return p.InstallBinary(ctx, c, constants.ComponentEtcd)
	}
	changed, err := kubeletpkg.InstallComponentChanged(ctx, c.Paths, c.Release, c.BOM,
		func(format string, args ...any) { c.Reporter().Infof(format, args...) }, constants.ComponentEtcd)
	if err != nil {
		return false, fmt.Errorf("安装 etcd 二进制失败：%w", err)
	}
	return changed, nil
}

// startLocal 准备数据目录、写入 etcd 文件并启动本机 etcd。
func (p *Phase) startLocal(ctx context.Context, c *phase.Context, prov etcdapi.Provider, file render.File, content []byte) error {
	local := prov.Local()
	// etcd 是宿主二进制，必须先从离线物料安装到 /usr/local/bin。
	// 真机实测：漏了这一步，unit 启动即 203/EXEC（Unable to locate executable
	// '/usr/local/bin/etcd'），etcd phase 等满 5 分钟后失败。
	binaryChanged, err := p.installBinary(ctx, c)
	if err != nil {
		return err
	}
	if err := p.local().PrepareDir(local.DataDir, 0o700); err != nil {
		return fmt.Errorf("准备数据目录 %s 失败：%w；确认 /var/lib 可写且分区有足够空间", local.DataDir, err)
	}
	live, hadLive := render.ReadLive(file)
	unitChanged := !hadLive || string(live.Content) != string(content)
	pendingBefore := phase.HasPendingRestart(c, restartMarkerName)
	services := p.services()
	active, activeErr := services.IsActive(ctx, local.ServiceName)
	if err := phase.WriteRestartMarker(c, restartMarkerName, []string{local.ServiceName},
		"etcd 文件已更新，等待 etcd 重启"); err != nil {
		return err
	}
	if err := p.applyLocal(c, file, content); err != nil {
		return err
	}
	if err := services.DaemonReload(ctx); err != nil {
		return fmt.Errorf("%w；确认 %s 语法正确", err, file.Path)
	}
	if err := services.Action(ctx, local.ServiceName, "enable"); err != nil {
		return fmt.Errorf("设置 %s 开机自启失败：%w", local.ServiceName, err)
	}
	// unit 内容变化、二进制变化（release 变化）、或上一次重启未完成，且 etcd 已在
	// 运行时必须 restart：start 对 active unit 是 no-op，新 flag/新二进制永远不生效。
	restartNeeded := unitChanged || binaryChanged || pendingBefore || patchUpgrade(c)
	action := "start"
	if restartNeeded && activeErr == nil && active {
		if binaryChanged && !unitChanged {
			c.Reporter().Infof("etcd 二进制已更新，重启 %s 以加载新版本", local.ServiceName)
		}
		action = "restart"
	}
	if err := services.Action(ctx, local.ServiceName, action); err != nil {
		return fmt.Errorf("%s %s 失败：%w；查看 journalctl -u %s", action, local.ServiceName, err, local.ServiceName)
	}
	return nil
}

// waitHealthyLocal 有界轮询本机 endpoint，直到健康或超时。
func (p *Phase) waitHealthyLocal(ctx context.Context, c *phase.Context, prov etcdapi.Provider, cli etcdapi.API) error {
	local := prov.Local()
	opts := p.pollOptions(c)
	timeout := opts.Timeout
	err := phase.Poll(ctx, opts, func() (bool, error) {
		st, err := cli.Status(ctx, local.ClientURL)
		switch {
		case err == nil && st.Healthy:
			c.Reporter().Infof("本机 etcd 已就绪（%s，raftIndex=%d）", local.ClientURL, st.RaftIndex)
			return true, nil
		case err != nil:
			return false, err
		default:
			return false, fmt.Errorf("自报错误：%s", strings.Join(st.Errors, "; "))
		}
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("本机 etcd 在 %s 内没有就绪（%s）：%w；用 journalctl -u %s 查看 etcd 日志，确认数据目录与证书可读",
		timeout, local.ClientURL, err, local.ServiceName)
}

// dataInitialized 报告本机 etcd 是否已经初始化过（有 WAL/backend）。
func (p *Phase) dataInitialized(prov etcdapi.Provider) bool {
	return p.local().Exists(filepath.Join(prov.Local().DataDir, "member", "snap", "db"))
}

// configuredMember 报告本机是否在集群配置声明的 etcd 成员里。
func configuredMember(prov etcdapi.Provider, name string) bool {
	return slices.Contains(prov.ConfiguredNames(), name)
}
