package installopts

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/install"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/util/output"
)

// OptionsFor 根据命令 flag 与内存里的 JoinSecret 构造 install 选项。
// join 凭证不从文件读取：--token/--control-plane 直接从命令行传进来。
func OptionsFor(opts *options.GlobalOptions, cluster *clusterconfig.Cluster, join *clusterconfig.JoinSecret, forceInit bool) (*install.Options, error) {
	effectiveBOM, err := opts.EffectiveBOM(cluster)
	if err != nil {
		return nil, err
	}
	materialKey, err := material.KeyForNode(effectiveBOM)
	if err != nil {
		return nil, err
	}
	io := &install.Options{
		Cluster:              cluster,
		Release:              effectiveBOM.Release,
		MaterialKey:          materialKey,
		Node:                 opts.Node,
		AllowAddressMismatch: opts.AllowAddressMismatch,
		ForceInit:            forceInit,
		DryRun:               opts.DryRun,
		Wait:                 opts.Wait,
		Paths:                opts.Paths(),
		BOM:                  effectiveBOM,
		Report:               opts.Reporter,
		JoinSecret:           join,
	}
	// 集群级 phase（cluster-init、mark-control-plane、network、addon）
	// 需要凭据，而 admin.conf 由同一个 phase 序列里的 kubeconfig phase
	// 写出，所以这里只提供惰性构造函数，真正读凭据发生在 phase 执行时。
	io.ClientFunc = func() (kubernetes.Interface, error) { return utils.InstallClient(opts) }
	return io, nil
}

// RunInstall 执行 init / join / node repair 共用的步骤：
// 构造 install.Options → 应用命令专属映射 → Decide → 打印计划 → 加锁 → RunPlan。
// dry-run 同样走 RunPlan：Runner 在 dry-run 下只执行 Check 与 DescribeDryRun，
// 逐 phase 给出只读预览，不调用任何 phase 的 Run。
//
// configure 在 Decide **之前**调用：它只做 flag→Options 的映射（--replace-pki、
// --rebind-identity、--allow-release-mismatch、--diff、--timeout），而这些字段
// 正是 Decide 用来做守卫判断的输入。以前映射发生在 Decide 之后，导致
// `--rebind-identity`/`--allow-release-mismatch` 永远到不了第一次判定——用户
// 收到的错误提示让他加的 flag 正是他已经加了的那个。
//
// ran=false 表示 dry-run：调用方不要再写任何旁路产物。
func RunInstall(
	cmd *cobra.Command,
	opts *options.GlobalOptions,
	cluster *clusterconfig.Cluster,
	join *clusterconfig.JoinSecret,
	forceInit bool,
	action install.Action,
	only []string,
	configure func(*install.Options) error,
) (result *install.Result, ran bool, err error) {
	io, err := OptionsFor(opts, cluster, join, forceInit)
	if err != nil {
		return nil, false, err
	}
	return runInstall(cmd, opts, io, action, only, configure)
}

// runInstall 是 init / join / repair 共用的执行序列。
func runInstall(
	cmd *cobra.Command,
	opts *options.GlobalOptions,
	io *install.Options,
	action install.Action,
	only []string,
	configure func(*install.Options) error,
) (result *install.Result, ran bool, err error) {
	io.ForceAction = action
	io.Only = only
	if configure != nil {
		if err := configure(io); err != nil {
			return nil, false, err
		}
	}
	plan, err := install.Decide(cmd.Context(), io)
	if err != nil {
		return nil, false, err
	}
	printPlan(cmd, opts, plan)
	lk, err := opts.LockForWrite()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = lk.Close() }()
	// 复用上面已经判定的计划：Run 不再第二次 Decide（身份解析、目录遍历只做一遍）。
	result, err = install.RunPlan(cmd.Context(), io, plan)
	if opts.DryRun {
		// dry-run 的 result 只是预览副产物：调用方约定 ran=false、result=nil，
		// 不再写任何旁路产物。
		return nil, false, err
	}
	warnPending(opts, result)
	return result, true, err
}

// printPlan 把计划写到命令的输出流；进度已改到 stderr（--output json|yaml、
// token create 打印 join 命令）时计划同样走 stderr，避免污染 stdout 正文。
func printPlan(cmd *cobra.Command, opts *options.GlobalOptions, plan *install.Plan) {
	planOut := cmd.OutOrStdout()
	if opts.Reporter != nil && opts.Reporter.ProgressRedirected() {
		planOut = cmd.ErrOrStderr()
	}
	width := output.TerminalWidth(planOut)
	if width == 0 && opts.Reporter != nil && opts.Reporter.Width > 0 {
		width = opts.Reporter.Width
	}
	if width == 0 {
		width = 100
	}
	_, _ = fmt.Fprint(planOut, plan.DescribeAt(width))
	// 计划与第一个 phase 之间留一行空行，长任务的分段更清楚。
	_, _ = fmt.Fprintln(planOut)
}

// warnPending 提示"执行成功但尚未收敛"的 phase（下一次 repair 会继续）。
func warnPending(opts *options.GlobalOptions, result *install.Result) {
	if result == nil || len(result.Summary.Pending) == 0 {
		return
	}
	opts.ReporterOrDiscard().Warnf("the following phases succeeded but have not converged yet (the next repair will continue): %s",
		strings.Join(result.Summary.Pending, ", "))
}
