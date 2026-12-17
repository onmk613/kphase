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
const resetLong = `备份 PKI 与静态加密配置（/etc/kubernetes/encryption）后删除
/etc/kubernetes 与 kubelet/etcd 数据目录，并清理 kphase 创建的 iptables/ipvs
规则、网络接口、CNI 配置与 unit。

--leave 先执行退群流程（cordon、删除 Node、移除 etcd 成员；驱逐由 kubectl drain 完成）再做本机
reset；命令默认要求确认，-y/--assume-yes 跳过。

--purge 在 reset 基础上继续删除运行二进制（/usr/local/bin 中 BOM 声明的文件）、
CNI 插件、containerd 配置/数据、/usr/local/kphase 状态与物料、运行时 unit；
PKI 会先备份到 <data-dir>/backup/<timestamp>/。--purge 不能与 --keep-data /
--keep-hostinit 同时使用。`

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
		Short: "重置本机，或让本节点退出集群",
		Long:  resetLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if purge && (keepData || keepHostInit) {
				return fmt.Errorf("--purge 会删除二进制、数据目录和主机改动，不能与 --keep-data/--keep-hostinit 同时使用")
			}
			if leaveCluster {
				// --leave 会先退群再走同一套本机 reset，因此这里必须把两个 keep 开关
				// 一起传下去：漏传会让 `reset --leave --keep-data` 静默删掉数据目录。
				return runLeave(cmd, opts, keepData, keepHostInit, purge, forceLeave, newClient)
			}
			if cmd.Flags().Changed("kubeconfig") {
				return fmt.Errorf("--kubeconfig 只在 --leave 时使用：不退群的本机重置不访问 apiserver")
			}
			if cmd.Flags().Changed("force-leave") {
				return fmt.Errorf("--force-leave 只在 --leave 时使用")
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
			prompt := "确定重置本机并删除 kphase 管理的文件？"
			if purge {
				prompt = fmt.Sprintf("确定彻底清理本机（二进制/CNI/containerd 数据/配置/服务/物料）？将删除 %s 与 %s",
					paths.Kphase(), containerdDataDirFor(cluster))
			}
			// 提示写 stderr：--output json 的 stdout 不能被 [y/N] 污染。
			if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
				opts.AssumeYes, opts.DryRun, prompt); err != nil {
				return err
			}
			ro := &kphasereset.Options{
				Paths:             paths,
				KeepData:          keepData,
				KeepHostInit:      keepHostInit,
				Purge:             purge,
				ContainerdDataDir: containerdDataDirFor(cluster),
				CNIPlugin:         cniPluginFor(cluster),
				DryRun:            opts.DryRun,
				Report:            opts.Reporter,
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
	cmd.Flags().BoolVar(&keepData, "keep-data", false, "保留 etcd 与 kubelet 数据目录")
	cmd.Flags().BoolVar(&keepHostInit, "keep-hostinit", false, "保留主机初始化改动")
	cmd.Flags().BoolVar(&leaveCluster, "leave", false, "先让本节点退出集群，再重置本机")
	cmd.Flags().BoolVar(&purge, "purge", false, "彻底清理运行二进制、CNI、containerd 配置/数据和 /usr/local/kphase（不可与 keep 开关同用）")
	cmd.Flags().BoolVar(&forceLeave, "force-leave", false, "退群时跳过 cordon 失败与 etcd 法定人数校验（节点已损坏时使用）")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.AssumeYesFlag|options.DryRunFlag|options.KubeconfigFlag|options.DataDirFlag))
}

// runLeave 执行 --leave：退群（含 etcd 成员移除与 Node 删除）后再 reset。
func runLeave(cmd *cobra.Command, opts *options.GlobalOptions, keepData, keepHostInit, purge, forceLeave bool, newClient clusterClientFunc) error {
	if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
		opts.AssumeYes, opts.DryRun, "确定让本节点退出集群并清理本机？"); err != nil {
		return err
	}
	lk, err := opts.LockForWrite()
	if err != nil {
		return err
	}
	defer func() { _ = lk.Close() }()
	lo, err := newLeaveOptions(opts, keepData, keepHostInit, purge, forceLeave, newClient)
	if err != nil {
		return err
	}
	res, err := kphasereset.Leave(cmd.Context(), lo)
	printLeaveResult(opts, res, "本节点已退出集群")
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
		report.Infof("dry-run：将删除 %d 项受管路径，PKI 将备份到 %s/<时间戳>/pki",
			len(res.WouldDelete), backup)
		return
	}
	report.Infof("已删除 %d 项受管路径", len(res.Deleted))
	if res.BackupDir != "" {
		report.Infof("备份目录：%s（pki、encryption 按存在情况）", res.BackupDir)
	}
	for _, item := range res.Skipped {
		report.Infof("已跳过：%s", item)
	}
	for _, item := range res.NetworkErrors {
		report.Warnf("网络清理未完成：%s", item)
	}
	for _, item := range res.Warnings {
		report.Warnf("%s", item)
	}
	if runErr != nil {
		// 选项校验失败时 Run 在任何删除之前返回：不能把它打印成"重置完成"。
		report.Result(false, "本机重置未完成（%s）：%v", resetStepSummary(res), runErr)
		return
	}
	report.Result(true, "本机重置完成（%s）", resetStepSummary(res))
}

// resetStepSummary 汇总五步的执行情况。
func resetStepSummary(res *kphasereset.Result) string {
	steps := make([]string, 0, len(res.Steps))
	for _, step := range res.Steps {
		state := string(step.Step)
		if !step.Done {
			state += "(未完成)"
		}
		steps = append(steps, state)
	}
	if len(steps) == 0 {
		return "无步骤"
	}
	return strings.Join(steps, " → ")
}
