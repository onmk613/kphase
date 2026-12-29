package reset

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	kphasereset "github.com/onmk613/kphase/internal/reset"
)

// resetLong 是 `kphase reset` 的帮助说明。
const resetLong = `Back up PKI and the encryption configuration (/etc/kubernetes/encryption), then remove
/etc/kubernetes and the kubelet/etcd data directories, and clean up kphase-created iptables/ipvs
rules, network interfaces, CNI configuration, and units.

--leave first runs the leave flow (cordon, delete Node, remove etcd member; draining is left to kubectl drain)
and then resets this host; confirmation is required by default and -y/--assume-yes skips it.

--purge additionally removes runtime binaries (the files declared by the BOM in /usr/local/bin),
CNI plugins, containerd configuration/data, /usr/local/kphase state and artifacts, and runtime units;
PKI is backed up first to <data-dir>/backup/<timestamp>/. --purge cannot be combined with --keep-data /
--keep-hostinit.`

// clusterClientFunc 构造集群客户端。生产使用 utils.NewClusterClient；
// 命令组通过参数接收它，调用方可以传入替代实现，不需要改包级变量。
type clusterClientFunc func(*options.GlobalOptions) (kubernetes.Interface, error)

func New(opts *options.GlobalOptions) *cobra.Command {
	return newWithClient(opts, utils.NewClusterClient)
}

func newWithClient(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	var (
		keepData     bool
		keepHostInit bool
		leaveCluster bool
		purge        bool
		forceLeave   bool
	)
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Reset this host, or remove this node from the cluster",
		Long:  resetLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if purge && (keepData || keepHostInit) {
				return fmt.Errorf("--purge removes binaries, data directories, and host changes; it cannot be combined with --keep-data/--keep-hostinit")
			}
			if leaveCluster {
				// --leave 会先退群再走同一套本机 reset，因此这里必须把两个 keep 开关
				// 一起传下去：漏传会让 `reset --leave --keep-data` 静默删掉数据目录。
				return runLeave(cmd, opts, keepData, keepHostInit, purge, forceLeave, newClient)
			}
			if cmd.Flags().Changed("kubeconfig") {
				return fmt.Errorf("--kubeconfig is only used with --leave: a local reset that does not leave the cluster does not contact the apiserver")
			}
			if cmd.Flags().Changed("force-leave") {
				return fmt.Errorf("--force-leave is only used with --leave")
			}
			// 配置加载必须是严格的：reset 是破坏性命令，默认 cluster.yaml 存在但
			// 解析失败（而不是不存在）时，按默认运行时/数据目录去清理会删错目录。
			cluster, err := loadClusterForReset(opts)
			if err != nil {
				return err
			}
			paths := opts.Paths()
			if cluster != nil {
				paths = cluster.WithDataDirs(paths)
			}
			skips := dataDirSkipsFor(cluster, opts)
			prompt := "Reset this host and delete the files managed by kphase?"
			if purge {
				if skips.Containerd {
					prompt = fmt.Sprintf("Permanently clean this host (binaries/CNI/config/services/artifacts)? This will delete %s", paths.Kphase())
				} else {
					prompt = fmt.Sprintf("Permanently clean this host (binaries/CNI/containerd data/config/services/artifacts)? This will delete %s and %s",
						paths.Kphase(), containerdDataDirFor(cluster))
				}
			}
			// 提示写 stderr：--output json 的 stdout 不能被 [y/N] 污染。
			if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
				opts.AssumeYes, opts.DryRun, prompt); err != nil {
				return err
			}
			ro := &kphasereset.Options{
				Paths:              paths,
				KeepData:           keepData,
				KeepHostInit:       keepHostInit,
				Purge:              purge,
				ContainerdDataDir:  containerdDataDirFor(cluster),
				SkipKubeletData:    skips.Kubelet,
				SkipEtcdData:       skips.Etcd,
				SkipContainerdData: skips.Containerd,
				KubeRouterEnabled:  kubeRouterEnabledFor(cluster),
				DryRun:             opts.DryRun,
				Report:             opts.Reporter,
			}
			lk, err := opts.LockForWrite()
			if err != nil {
				return err
			}
			defer func() { _ = lk.Close() }()
			res, err := kphasereset.Run(cmd.Context(), ro)
			printResetResult(opts, res, err)
			return err
		},
	}
	cmd.Flags().BoolVar(&keepData, "keep-data", false, "keep etcd and kubelet data directories")
	cmd.Flags().BoolVar(&keepHostInit, "keep-hostinit", false, "keep host initialization changes")
	cmd.Flags().BoolVar(&leaveCluster, "leave", false, "remove this node from the cluster before resetting the host")
	cmd.Flags().BoolVar(&purge, "purge", false, "also remove runtime binaries, CNI, containerd configuration/data, and /usr/local/kphase (cannot be combined with the keep flags)")
	cmd.Flags().BoolVar(&forceLeave, "force-leave", false, "skip cordon failures and the etcd quorum check when leaving the cluster (for a damaged node)")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.AssumeYesFlag|options.DryRunFlag|options.KubeconfigFlag|options.DataDirFlag))
}

// runLeave 执行 --leave：退群（含 etcd 成员移除与 Node 删除）后再 reset。
func runLeave(cmd *cobra.Command, opts *options.GlobalOptions, keepData, keepHostInit, purge, forceLeave bool, newClient clusterClientFunc) error {
	if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
		opts.AssumeYes, opts.DryRun, "Remove this node from the cluster and clean this host?"); err != nil {
		return err
	}
	lk, err := opts.LockForWrite()
	if err != nil {
		return err
	}
	defer func() { _ = lk.Close() }()
	lo, err := newLeaveOptions(opts, keepData, keepHostInit, purge, forceLeave, newClient)
	if err != nil {
		printLeaveResult(opts, nil, "", err)
		return err
	}
	res, err := kphasereset.Leave(cmd.Context(), lo)
	printLeaveResult(opts, res, "This node has left the cluster", err)
	return err
}

// printResetResult 输出重置摘要（dry-run 输出"将删除"清单的条数，清单本身由
// internal/reset 逐步打印）。
func printResetResult(opts *options.GlobalOptions, res *kphasereset.Result, runErr error) {
	if res == nil {
		return
	}
	report := opts.Reporter
	if res.DryRun {
		backup := res.BackupBase
		if backup == "" {
			backup = opts.Paths().Backup()
		}
		report.Infof("dry-run: would delete %d managed paths; PKI would be backed up to %s/<timestamp>/pki",
			len(res.WouldDelete), backup)
		return
	}
	report.Infof("Deleted %d managed paths", len(res.Deleted))
	if res.BackupDir != "" {
		report.Infof("Backup directory: %s (pki and encryption are included when present)", res.BackupDir)
	}
	for _, item := range res.Skipped {
		report.Infof("Skipped: %s", item)
	}
	for _, item := range res.NetworkErrors {
		report.Warnf("network cleanup incomplete: %s", item)
	}
	for _, item := range res.Warnings {
		report.Warnf("%s", item)
	}
	if runErr != nil {
		// 选项校验失败时 Run 在任何删除之前返回：不能把它打印成"重置完成"。
		report.Result(false, "Host reset incomplete (%s): %v", resetStepSummary(res), runErr)
		return
	}
	report.Result(true, "Host reset complete (%s)", resetStepSummary(res))
}

// resetStepSummary 汇总五步的执行情况。
func resetStepSummary(res *kphasereset.Result) string {
	steps := make([]string, 0, len(res.Steps))
	for _, step := range res.Steps {
		state := string(step.Step)
		if !step.Done {
			state += " (incomplete)"
		}
		steps = append(steps, state)
	}
	if len(steps) == 0 {
		return "no steps"
	}
	return strings.Join(steps, " → ")
}
