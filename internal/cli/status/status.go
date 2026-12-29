package status

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/certrenew"
	"github.com/onmk613/kphase/internal/cli/cert"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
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
	"github.com/onmk613/kphase/internal/reset"
	"github.com/onmk613/kphase/internal/systemd"
)

// systemd unit 名。组件 unit 统一是 <组件名>.service；证书续期 timer 的 unit 名
// 与 `cert timer install` 写出的一致（从 cert 包导出）。
const (
	kubeletUnit   = constants.ComponentKubelet + ".service"
	runtimeUnit   = reset.RuntimeUnitName
	apiserverUnit = constants.ComponentAPIServer + ".service"
	cmUnit        = constants.ComponentControllerManager + ".service"
	schedulerUnit = constants.ComponentScheduler + ".service"
	etcdUnit      = constants.ComponentEtcd + ".service"
	kubeVipUnit   = constants.ComponentKubeVIP + ".service"
)

const statusLong = `Read-only summary of this host's state: identity resolution (the former whoami command is now included), release,
desired snapshot drift, latest phase results, pending restart markers, certificate expiry, systemd units,
and Kubernetes Node readiness.

This command does not modify any files. It queries the Kubernetes Node with --kubeconfig, the local
admin.conf, or (on a worker) kubelet.conf. On an installed node, an unbuildable client or failed Node
query is reported in checkErrors rather than silently skipped. Use it instead of manually inspecting
state/*.json, systemctl output, and certificate files.`

// PhaseView 是单个 phase 的最近一次记录。
type PhaseView struct {
	Name        string    `json:"name"`
	Done        bool      `json:"done"`
	AlreadyDone bool      `json:"alreadyDone,omitzero"`
	AppliedAt   time.Time `json:"appliedAt,omitzero"`
	Error       string    `json:"error,omitempty"`
}

// CertView 是证书汇总。
type CertView struct {
	Total    int      `json:"total"`
	Expiring int      `json:"expiring"`
	Expired  int      `json:"expired"`
	Earliest string   `json:"earliest,omitempty"`
	Names    []string `json:"expiringNames,omitempty"`
}

// UnitView 是 systemd unit 状态。
type UnitView struct {
	Unit           string `json:"unit"`
	Required       bool   `json:"required,omitzero"`
	Active         *bool  `json:"active,omitzero"`
	Enabled        *bool  `json:"enabled,omitzero"`
	Result         string `json:"result,omitempty"`
	ExecMainStatus string `json:"execMainStatus,omitempty"`
	NextRun        string `json:"nextRun,omitempty"`
	Error          string `json:"error,omitempty"`
}

// Report 是 status 的机器可读负载。
type Report struct {
	ConfigName    string      `json:"configName,omitempty"`
	NodeName      string      `json:"nodeName,omitempty"`
	Address       string      `json:"address,omitempty"`
	Roles         []string    `json:"roles,omitempty"`
	Installed     bool        `json:"installed"`
	ClusterID     string      `json:"clusterID,omitempty"`
	InstalledRel  string      `json:"installedRelease,omitempty"`
	InstalledName string      `json:"installedNodeName,omitempty"`
	Warnings      []string    `json:"warnings,omitempty"`
	RunningRel    string      `json:"runningRelease,omitempty"`
	DesiredFiles  int         `json:"desiredFiles,omitzero"`
	DesiredDrift  []string    `json:"desiredDrift,omitempty"`
	Pending       []string    `json:"pendingRestarts,omitempty"`
	Phases        []PhaseView `json:"phases,omitempty"`
	Certs         *CertView   `json:"certs,omitzero"`
	Units         []UnitView  `json:"units,omitempty"`
	// VIPReady 是启用了 kube-vip 的 master 上 VIP /readyz 探测结果。
	VIPReady    *bool  `json:"vipReady,omitzero"`
	VIPMessage  string `json:"vipMessage,omitempty"`
	NodeReady   *bool  `json:"nodeReady,omitzero"`
	NodeMessage string `json:"nodeMessage,omitempty"`
	// SharedConfigDigest 是本机 cluster.yaml 的共享字段摘要。
	SharedConfigDigest string   `json:"sharedConfigDigest,omitempty"`
	ConfigDigestDrift  []string `json:"configDigestDrift,omitempty"`
	DataDir            string   `json:"dataDir"`
	ClusterConfig      string   `json:"clusterConfig,omitempty"`
	// Problems 是 --check 使用的阻塞项；非空时 status --check 返回非 0。
	Problems []string `json:"problems,omitempty"`
	// CheckErrors 是“该检查但无法可靠完成”的项（配置读不到、快照/证书损坏等）。
	// 它们不能被当作健康（假绿），--check 会合并进 Problems。
	CheckErrors []string `json:"checkErrors,omitempty"`
}

// New 返回 `kphase status`。
func New(opts *options.GlobalOptions) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Read-only summary of this host's convergence state (identity/certs/units/Node)",
		Long:  statusLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep, err := collect(cmd.Context(), opts)
			if err != nil {
				return err
			}
			rep.Problems = rep.problems()
			if err := utils.Print(cmd.OutOrStdout(), opts.Output, rep, func(w io.Writer) error {
				printTable(w, rep)
				return nil
			}); err != nil {
				return err
			}
			if check && len(rep.Problems) > 0 {
				return fmt.Errorf("status check failed: %s", strings.Join(rep.Problems, "; "))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "health-check mode: exit non-zero when problems are found (see the problems field)")
	return options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.AllowAddressMismatchFlag|options.OutputFlag|
			options.KubeconfigFlag|options.DataDirFlag)
}

func collect(ctx context.Context, opts *options.GlobalOptions) (*Report, error) {
	rep := &Report{DataDir: opts.Paths().Kphase(), RunningRel: bom.MustLoad().Release}
	cluster, err := opts.LoadCluster()
	if err != nil {
		// status 允许在配置缺失时仍给出本机身份/证书信息。
		rep.NodeMessage = err.Error()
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
	var node *clusterconfig.NodeConfig
	if installed, err := (&identity.Store{Dir: opts.Paths().Kphase()}).Load(); err == nil {
		node = installed
	} else {
		rep.CheckErrors = append(rep.CheckErrors, "failed to read local identity: "+err.Error())
	}
	rep.Installed = node != nil
	if node != nil {
		rep.ClusterID = node.ClusterID
		rep.InstalledRel = node.Release
		rep.InstalledName = node.NodeName
	}
	if cluster != nil {
		resolver := &identity.Resolver{NodeConfigPath: opts.Paths().NodeConfig()}
		res, err := resolver.Resolve(cluster, opts.Node, opts.AllowAddressMismatch)
		if err != nil {
			return nil, err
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
		if client, err := utils.InstallClient(opts); err == nil {
			digests, derr := clusterops.ReadConfigDigests(ctx, client)
			if derr != nil {
				rep.CheckErrors = append(rep.CheckErrors, "failed to read the cluster shared config digest: "+derr.Error())
			} else if digests.Shared == "" {
				rep.CheckErrors = append(rep.CheckErrors, "the cluster has not published sharedConfigDigest yet; run node repair on a master")
			} else if drift, derr := clusterops.CompareConfigDigests(cluster, digests, hasRole(rep.Roles, "master")); derr != nil {
				rep.CheckErrors = append(rep.CheckErrors, "failed to compare shared config digests: "+derr.Error())
			} else {
				rep.ConfigDigestDrift = append(rep.ConfigDigestDrift, drift...)
			}
		}
	}

	// desired 快照漂移：只与“上次应用”比较，不重新渲染（避免把集群无关的
	// 当前配置差异误报成漂移；那属于 node repair --diff）。
	snapshot, snapErr := render.NewStore(paths).Restore()
	if snapErr != nil {
		rep.CheckErrors = append(rep.CheckErrors, "failed to read the desired snapshot: "+snapErr.Error())
	} else if snapshot == nil {
		if rep.Installed {
			rep.CheckErrors = append(rep.CheckErrors, "desired snapshot is missing; cannot check file drift")
		}
	} else {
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

	// phase 记录。
	if records, err := phase.NewFileStore(paths).Load("install"); err == nil {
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

	// 待重启标记。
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
		sort.Strings(rep.Pending)
	}

	// cert renew 自己的待重启标记（与 phase 的 restart-*.json 同构但独立）。
	if pending, err := certrenew.PendingRestarts(paths); err == nil && len(pending) > 0 {
		rep.Pending = append(rep.Pending, "cert-renew:"+strings.Join(pending, ","))
		sort.Strings(rep.Pending)
	}

	// 证书。
	if statuses, err := certrenew.CheckExpiration(certrenew.Options{
		Paths: paths, Cluster: cluster, Now: time.Now,
	}); err == nil {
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
	} else {
		rep.CheckErrors = append(rep.CheckErrors, "certificate check failed: "+err.Error())
	}

	// systemd unit（只在 Linux 上查询；其它平台保留错误信息）。
	if runtime.GOOS == "linux" {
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
			units = append(units, cert.CertRenewUnit, cert.CertRenewService)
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

	// kube-vip VIP 健康：unit active 还不够，必须真的能从 VIP 访问 /readyz。
	if hasRole(rep.Roles, "master") && cluster != nil && cluster.ControlPlane.KubeVIPEnabled() {
		if address, ok := cluster.KubeVIPAddress(); ok {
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
			} else {
				ready = true
			}
		}
	}

	// Node Ready：安装后的 worker 只有 kubelet.conf，必须用 InstallClient
	// （admin.conf → kubelet.conf）构造客户端，不能把它静默跳过。纯控制面
	// master 不运行 kubelet，未安装节点也尚未注册 Node，都不检查。
	checkNodeReady(ctx, opts, rep, utils.InstallClient)
	return rep, nil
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
		if u.Unit == cert.CertRenewService && u.Result == "failed" {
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

func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func writeln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func printTable(w io.Writer, rep *Report) {
	pairs := map[string]string{
		"configName":         rep.ConfigName,
		"nodeName":           rep.NodeName,
		"installedName":      rep.InstalledName,
		"address":            rep.Address,
		"roles":              strings.Join(rep.Roles, ","),
		"installed":          term.YesNo(rep.Installed),
		"clusterID":          rep.ClusterID,
		"installedRelease":   rep.InstalledRel,
		"runningRelease":     rep.RunningRel,
		"dataDir":            rep.DataDir,
		"sharedConfigDigest": rep.SharedConfigDigest,
	}
	_, _ = fmt.Fprint(w, term.KeyValuesAligned(pairs))
	if len(rep.Warnings) > 0 {
		writeln(w, "\nWarnings:")
		for _, warning := range rep.Warnings {
			writef(w, "  - %s\n", warning)
		}
	}
	if len(rep.CheckErrors) > 0 {
		writeln(w, "\nChecks that could not complete reliably:")
		for _, message := range rep.CheckErrors {
			writef(w, "  - %s\n", message)
		}
	}
	if rep.Certs != nil {
		writef(w, "\nCertificates: %d total, %d expiring or expired (earliest expiry: %s)\n",
			rep.Certs.Total, rep.Certs.Expiring, valueOrDash(rep.Certs.Earliest))
		for _, name := range rep.Certs.Names {
			writef(w, "  - %s\n", name)
		}
	}
	if rep.DesiredFiles > 0 || len(rep.DesiredDrift) > 0 {
		writef(w, "\nDesired snapshot: %d files, %d drifted\n", rep.DesiredFiles, len(rep.DesiredDrift))
		for _, item := range rep.DesiredDrift {
			writef(w, "  - %s\n", item)
		}
	}
	if len(rep.ConfigDigestDrift) > 0 {
		writeln(w, "\nShared config digest drift:")
		for _, item := range rep.ConfigDigestDrift {
			writef(w, "  - %s\n", item)
		}
	}
	if len(rep.Pending) > 0 {
		writef(w, "\nPending restarts: %s\n", strings.Join(rep.Pending, ", "))
	}
	if len(rep.Problems) > 0 {
		writeln(w, "\nProblems (--check exits non-zero):")
		for _, p := range rep.Problems {
			writef(w, "  - %s\n", p)
		}
	}
	if len(rep.Phases) > 0 {
		writeln(w, "\nLatest phase results:")
		for _, p := range rep.Phases {
			status := "incomplete"
			if p.Done {
				status = "done"
			}
			if p.AlreadyDone {
				status += " (skipped)"
			}
			if p.Error != "" {
				status = "failed: " + p.Error
			}
			writef(w, "  %-20s %s\n", p.Name, status)
		}
	}
	if len(rep.Units) > 0 {
		writeln(w, "\nUnits:")
		for _, u := range rep.Units {
			req := ""
			if u.Required {
				req = " required"
			}
			extra := ""
			if u.Result != "" {
				extra += " result=" + u.Result
			}
			if u.ExecMainStatus != "" && u.ExecMainStatus != "0" {
				extra += " exit=" + u.ExecMainStatus
			}
			if u.NextRun != "" {
				extra += " next=" + u.NextRun
			}
			writef(w, "  %-32s active=%s enabled=%s%s%s %s\n", u.Unit,
				boolValue(u.Active), boolValue(u.Enabled), req, extra, u.Error)
		}
	}
	if rep.NodeReady != nil {
		writef(w, "\nNode Ready: %s %s\n", term.YesNo(*rep.NodeReady), rep.NodeMessage)
	} else if rep.NodeMessage != "" {
		writef(w, "\nNode: %s\n", rep.NodeMessage)
	}
}

func valueOrDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func boolValue(v *bool) string {
	if v == nil {
		return "-"
	}
	if *v {
		return "yes"
	}
	return "no"
}
