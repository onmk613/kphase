package status

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/certrenew"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/clusterops"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/systemd"
)

func collect(ctx context.Context, opts *options.GlobalOptions) (*Report, error) {
	rep := &Report{}
	cluster, paths := collectBase(opts, rep)
	if err := collectIdentity(ctx, opts, rep, cluster); err != nil {
		return nil, err
	}
	collectDesiredDrift(rep, cluster, paths)
	collectPhaseRecords(rep, paths)
	collectPendingRestarts(rep, paths)
	collectCerts(rep, cluster, paths)
	collectUnits(ctx, rep, cluster)
	collectVIP(ctx, rep, cluster)
	// Node Ready：安装后的 worker 只有 kubelet.conf，必须用 InstallClient
	// （admin.conf → kubelet.conf）构造客户端，不能把它静默跳过。纯控制面
	// master 不运行 kubelet，未安装节点也尚未注册 Node，都不检查。
	checkNodeReady(ctx, opts, rep, utils.InstallClient)
	return rep, nil
}

// collectBase 读取集群配置与本机路径，填充发布号等基础信息。
// 配置缺失不阻断 status：记录错误后继续给出本机身份/证书信息。
func collectBase(opts *options.GlobalOptions, rep *Report) (*clusterconfig.Cluster, constants.Paths) {
	rep.DataDir = opts.Paths().Kphase()
	rep.RunningRel = bom.MustLoad().Release
	cluster, err := opts.LoadCluster()
	if err != nil {
		// 配置错误只记入 CheckErrors：NodeMessage 专用于 Node Ready 查询结果，
		// 混用会让表格把配置加载失败打印成 "Node: ..."。
		rep.CheckErrors = append(rep.CheckErrors, "failed to load cluster configuration: "+err.Error())
	}
	clusterPath, _ := opts.ClusterConfigPath()
	rep.ClusterConfig = clusterPath
	if cluster != nil {
		if effective, err := opts.EffectiveBOM(cluster); err == nil {
			rep.RunningRel = effective.Release
		}
	}
	paths := opts.Paths()
	if cluster != nil {
		paths = cluster.WithDataDirs(paths)
	}
	return cluster, paths
}

// collectIdentity 读取本机身份并解析节点信息；配置存在时同时计算共享摘要
// 与集群摘要漂移。
func collectIdentity(ctx context.Context, opts *options.GlobalOptions, rep *Report, cluster *clusterconfig.Cluster) error {
	node, err := (&identity.Store{Dir: opts.Paths().Kphase()}).Load()
	if err != nil {
		rep.CheckErrors = append(rep.CheckErrors, "failed to read local identity: "+err.Error())
	}
	rep.Installed = node != nil
	if node != nil {
		rep.ClusterID = node.ClusterID
		rep.InstalledRel = node.Release
		rep.InstalledName = node.NodeName
	}
	if cluster == nil {
		return nil
	}
	resolver := &identity.Resolver{NodeConfigPath: opts.Paths().NodeConfig()}
	res, err := resolver.Resolve(cluster, opts.Node, opts.AllowAddressMismatch)
	if err != nil {
		return err
	}
	rep.Warnings = append(rep.Warnings, res.Warnings...)
	rep.NodeName = res.NodeName()
	rep.Address = res.Address
	if res.Host != nil {
		rep.ConfigName = res.Host.Name
		for _, role := range res.Host.Roles {
			rep.Roles = append(rep.Roles, string(role))
		}
	}
	if digest, err := clusterconfig.SharedConfigDigest(cluster); err == nil {
		rep.SharedConfigDigest = digest
	}
	collectConfigDigest(ctx, opts, rep, cluster)
	return nil
}

// collectConfigDigest 读取集群发布的共享/控制面摘要并与本机配置比较。
func collectConfigDigest(ctx context.Context, opts *options.GlobalOptions, rep *Report, cluster *clusterconfig.Cluster) {
	client, err := utils.InstallClient(opts)
	if err != nil {
		return
	}
	digests, err := clusterops.ReadConfigDigests(ctx, client)
	if err != nil {
		rep.CheckErrors = append(rep.CheckErrors, "failed to read the cluster shared config digest: "+err.Error())
		return
	}
	if digests.Shared == "" {
		rep.CheckErrors = append(rep.CheckErrors, "the cluster has not published sharedConfigDigest yet; run node repair on a master")
		return
	}
	drift, err := clusterops.CompareConfigDigests(cluster, digests, hasRole(rep.Roles, "master"))
	if err != nil {
		rep.CheckErrors = append(rep.CheckErrors, "failed to compare shared config digests: "+err.Error())
		return
	}
	rep.ConfigDigestDrift = append(rep.ConfigDigestDrift, drift...)
}

// collectDesiredDrift 比较 desired 快照与磁盘现状：只与“上次应用”比较，不重新
// 渲染（避免把集群无关的当前配置差异误报成漂移；那属于 node repair --diff）。
func collectDesiredDrift(rep *Report, cluster *clusterconfig.Cluster, paths constants.Paths) {
	snapshot, snapErr := render.NewStore(paths).Restore()
	switch {
	case snapErr != nil:
		rep.CheckErrors = append(rep.CheckErrors, "failed to read the desired snapshot: "+snapErr.Error())
	case snapshot == nil:
		if rep.Installed {
			rep.CheckErrors = append(rep.CheckErrors, "desired snapshot is missing; cannot check file drift")
		}
	default:
		rep.DesiredFiles = len(snapshot.Files)
		etcdInitialized := cluster != nil && !cluster.ControlPlane.Etcd.IsExternal() &&
			etcdapi.DataInitialized(paths.EtcdData())
		if drift, derr := render.Drift(snapshot); derr == nil {
			for _, item := range drift {
				if ignorableEtcdBootstrapDrift(item, etcdInitialized) {
					continue
				}
				rep.DesiredDrift = append(rep.DesiredDrift, fmt.Sprintf("%s(%s)", item.File.Path, item.State))
			}
		} else {
			rep.CheckErrors = append(rep.CheckErrors, "failed to check desired snapshot drift: "+derr.Error())
		}
	}
}

// collectPhaseRecords 读取最近一次 install 的 phase 记录。
func collectPhaseRecords(rep *Report, paths constants.Paths) {
	records, err := phase.NewFileStore(paths).Load("install")
	if err != nil {
		return
	}
	names := make([]string, 0, len(records))
	for name := range records {
		names = append(names, name)
	}
	names = phase.SortCanonical(names)
	for _, name := range names {
		rec := records[name]
		rep.Phases = append(rep.Phases, PhaseView{
			Name: rec.Name, Done: rec.Done, AlreadyDone: rec.AlreadyDone,
			AppliedAt: rec.AppliedAt, Error: rec.Error,
		})
	}
}

// collectPendingRestarts 读取 phase 与 cert-renew 各自的待重启标记并排序。
func collectPendingRestarts(rep *Report, paths constants.Paths) {
	if entries, err := filepath.Glob(filepath.Join(paths.State(), "restart-*.json")); err == nil {
		for _, entry := range entries {
			data, err := os.ReadFile(entry)
			if err != nil {
				continue
			}
			var marker phase.RestartMarker
			if jsonx.Unmarshal(data, &marker) == nil {
				rep.Pending = append(rep.Pending, fmt.Sprintf("%s:%s", marker.Phase, strings.Join(marker.Components, ",")))
			}
		}
	}
	// cert renew 有自己的待重启标记（与 phase 的 restart-*.json 同构但独立）。
	if pending, err := certrenew.PendingRestarts(paths); err == nil && len(pending) > 0 {
		rep.Pending = append(rep.Pending, "cert-renew:"+strings.Join(pending, ","))
	}
	sort.Strings(rep.Pending)
}

// collectCerts 检查证书到期情况并汇总。
func collectCerts(rep *Report, cluster *clusterconfig.Cluster, paths constants.Paths) {
	statuses, err := certrenew.CheckExpiration(certrenew.Options{
		Paths: paths, Cluster: cluster, Now: time.Now,
	})
	if err != nil {
		rep.CheckErrors = append(rep.CheckErrors, "certificate check failed: "+err.Error())
		return
	}
	view := &CertView{Total: len(statuses)}
	var earliest time.Time
	for _, st := range statuses {
		if st.Expired {
			view.Expired++
		}
		if st.Warn || st.Expired {
			view.Expiring++
			view.Names = append(view.Names, st.Name)
		}
		if !st.NotAfter.IsZero() && (earliest.IsZero() || st.NotAfter.Before(earliest)) {
			earliest = st.NotAfter
		}
	}
	if !earliest.IsZero() {
		view.Earliest = earliest.UTC().Format(time.RFC3339)
	}
	sort.Strings(view.Names)
	rep.Certs = view
}

// collectUnits 查询本机 systemd unit 状态（只在 Linux 上查询）。
func collectUnits(ctx context.Context, rep *Report, cluster *clusterconfig.Cluster) {
	if runtime.GOOS != "linux" {
		return
	}
	mgr := systemd.Manager{Timeout: 5 * time.Second}
	required := requiredUnits(cluster, rep.Roles)
	units := []string{kubeletUnit, runtimeUnit,
		apiserverUnit, cmUnit, schedulerUnit, etcdUnit}
	// cert-renew timer 只能安装在 master 上（worker 没有 CA 私钥），
	// worker 上不列出，免得显示一排 "not-found" 噪音。
	if hasRole(rep.Roles, "master") {
		if cluster != nil && cluster.ControlPlane.KubeVIPEnabled() {
			units = append(units, kubeVipUnit)
		}
		units = append(units, constants.CertRenewTimer, constants.CertRenewService)
	}
	for _, unit := range units {
		view := UnitView{Unit: unit, Required: required[unit]}
		active, err := mgr.IsActive(ctx, unit)
		if err != nil {
			view.Error = err.Error()
		} else {
			view.Active = &active
		}
		enabled, err := mgr.IsEnabled(ctx, unit)
		if err == nil {
			view.Enabled = &enabled
		}
		if show, err := mgr.Show(ctx, unit, "Result", "ExecMainStatus", "NextElapseUSecRealtime"); err == nil {
			view.Result = show["Result"]
			view.ExecMainStatus = show["ExecMainStatus"]
			if raw := show["NextElapseUSecRealtime"]; raw != "" && raw != "n/a" {
				if usec, err := strconv.ParseInt(raw, 10, 64); err == nil && usec > 0 {
					view.NextRun = time.UnixMicro(usec).UTC().Format(time.RFC3339)
				}
			}
		}
		rep.Units = append(rep.Units, view)
	}
}

// collectVIP 探测 kube-vip VIP 的 /readyz：unit active 还不够，必须真的能
// 从 VIP 访问 apiserver。
func collectVIP(ctx context.Context, rep *Report, cluster *clusterconfig.Cluster) {
	if !hasRole(rep.Roles, "master") || cluster == nil || !cluster.ControlPlane.KubeVIPEnabled() {
		return
	}
	address, ok := cluster.KubeVIPAddress()
	if !ok {
		return
	}
	ready := false
	rep.VIPReady = &ready
	h := controlplane.HealthCheck{
		Scheme:  "https",
		Address: net.JoinHostPort(address, strconv.Itoa(cluster.APIServerPort())),
		Path:    "/readyz",
		Timeout: 3 * time.Second,
	}
	if err := controlplane.NewHTTPChecker().Check(ctx, h); err != nil {
		rep.VIPMessage = err.Error()
		return
	}
	ready = true
}

// checkNodeReady 查询本机 Node 的 Ready 条件并写入 rep。
// 只有已安装且应运行 Node 的角色才检查；安装后的节点构造客户端失败也是
// “该检查但无法完成”的错误，必须进入 CheckErrors，不能当成通过。
func checkNodeReady(ctx context.Context, opts *options.GlobalOptions, rep *Report, newClient func(*options.GlobalOptions) (kubernetes.Interface, error)) {
	if !rep.Installed || rep.NodeName == "" || !checksNodeReady(rep.Roles) {
		return
	}
	client, err := newClient(opts)
	if err != nil {
		rep.CheckErrors = append(rep.CheckErrors, "failed to query the Kubernetes Node: cannot build a Kubernetes client: "+err.Error())
		return
	}
	nodeObj, err := client.CoreV1().Nodes().Get(ctx, rep.NodeName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		ready := false
		rep.NodeReady = &ready
		rep.NodeMessage = "Node is not registered yet"
	case err != nil:
		rep.NodeMessage = err.Error()
		rep.CheckErrors = append(rep.CheckErrors, "failed to query the Kubernetes Node: "+err.Error())
	default:
		ready := nodeReady(nodeObj)
		rep.NodeReady = &ready
		if !ready {
			rep.NodeMessage = nodeConditionMessage(nodeObj)
		}
	}
}

// ignorableEtcdBootstrapDrift 报告一条 desired 漂移是否只是 etcd 数据目录初始化后
// 不再生效的 --initial-cluster / --initial-cluster-state 差异。
// 与 etcd phase 的 Check 同口径（internal/etcd.ArtifactMatches）：这两个 flag 保留
// 首次引导时的值，数据目录存在后 etcd 不再读取，因此不代表配置漂移；否则多 master
// 或扩容后 status 会把 etcd.service 永久报成漂移，而 node repair 并不会去改它。
func ignorableEtcdBootstrapDrift(item render.DriftItem, initialized bool) bool {
	if !initialized || item.State != render.DriftModified || item.File.Component != constants.ComponentEtcd {
		return false
	}
	live, ok := render.ReadLive(item.File)
	if !ok || live.Mode != item.File.Mode {
		return false
	}
	return etcdapi.ArtifactMatches(live.Content, item.File.Content, true)
}

// requiredUnits 返回本机角色下必须 active 的 unit。
// 纯控制面 master 不要求 kubelet/containerd。
func requiredUnits(cluster *clusterconfig.Cluster, roles []string) map[string]bool {
	required := map[string]bool{}
	if hasRole(roles, "master") {
		required[apiserverUnit] = true
		required[cmUnit] = true
		required[schedulerUnit] = true
		if cluster == nil || !cluster.ControlPlane.Etcd.IsExternal() {
			required[etcdUnit] = true
		}
		if cluster != nil && cluster.ControlPlane.KubeVIPEnabled() {
			required[kubeVipUnit] = true
		}
	}
	if hasRole(roles, "worker") {
		required[kubeletUnit] = true
		required[runtimeUnit] = true
	}
	return required
}

// hasRole 报告角色列表是否包含 role。
func hasRole(roles []string, role string) bool {
	return slices.Contains(roles, role)
}

// checksNodeReady 报告本机角色是否应该注册并运行 Node。
// 纯控制面 master（[master]）没有 kubelet，不存在 Node Ready 这一验收项；
// 混合节点（[master, worker]）与纯 worker 仍需要检查。
func checksNodeReady(roles []string) bool {
	return !hasRole(roles, "master") || hasRole(roles, "worker")
}

// problems 返回 --check 的阻塞项。expiring 只作为警告（timer/人工续期会处理），
// expired 才阻塞；unit 只在角色要求时检查。
func (r *Report) problems() []string {
	var out []string
	out = append(out, r.CheckErrors...)
	if !r.Installed {
		out = append(out, "not installed on this host (node.yaml is missing)")
	}
	if len(r.DesiredDrift) > 0 {
		out = append(out, fmt.Sprintf("desired snapshot has %d drifted entries", len(r.DesiredDrift)))
	}
	if len(r.ConfigDigestDrift) > 0 {
		out = append(out, "the shared configuration in cluster.yaml differs from the cluster's published value")
	}
	if len(r.Pending) > 0 {
		out = append(out, fmt.Sprintf("pending restarts: %s", strings.Join(r.Pending, ", ")))
	}
	if r.Certs != nil && r.Certs.Expired > 0 {
		out = append(out, fmt.Sprintf("%d certificates have expired", r.Certs.Expired))
	}
	if r.NodeReady != nil && !*r.NodeReady {
		out = append(out, "Kubernetes Node is not Ready")
	}
	if r.VIPReady != nil && !*r.VIPReady {
		message := "kube-vip VIP is not serving /readyz"
		if r.VIPMessage != "" {
			message += ": " + r.VIPMessage
		}
		out = append(out, message)
	}
	for _, u := range r.Units {
		if u.Required && (u.Active == nil || !*u.Active) {
			out = append(out, u.Unit+" is not active")
		}
		if u.Required && (u.Enabled == nil || !*u.Enabled) {
			out = append(out, u.Unit+" is not enabled")
		}
		if u.Unit == constants.CertRenewService && u.Result == "failed" {
			out = append(out, "certificate renewal timer last run failed (Result=failed)")
		}
	}
	return out
}

func nodeReady(node *corev1.Node) bool {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func nodeConditionMessage(node *corev1.Node) string {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return fmt.Sprintf("%s: %s", c.Reason, c.Message)
		}
	}
	return "Node Ready condition is missing"
}
