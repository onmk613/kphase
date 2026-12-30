package status

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/reset"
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
