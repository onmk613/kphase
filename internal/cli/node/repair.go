package node

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/installopts"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/clusterops"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/identity"
	installpkg "github.com/onmk613/kphase/internal/install"
)

// repairLong 是 `kphase node repair` 的帮助说明。
const repairLong = `幂等重跑已安装节点的完整 phase 列表，用于安装中途失败后的恢复。

不判断 init/join、不读取 join secret、也不探测集群；未安装节点（没有 node.yaml）
会被拒绝，请改用 kphase init 或 kphase join。

--only 只跑指定的 phase（逗号分隔，顺序按计划而不是命令行）。典型用法是改完
cluster.yaml 的 master 列表后只推 worker 的本地代理：
  kphase node repair -f cluster.yaml --only local-proxy
--only 只接受本机计划内的 phase，init/join 不支持。

--masters name=address 显式更新 master 列表（可重复，只增/改不删除）；没有
cluster.yaml、且 worker 不该读集群 topology 时，用它更新 local-proxy 后端。

--diff 只读：渲染本机期望状态并与磁盘比较，打印缺失/内容/残留/权限差异
（Secret 只报状态，不打印内容），不做任何写入；此时不接受 --only。
--exit-code 与 --diff 同用：发现差异时返回非 0，便于 CI 判断。
--allow-release-mismatch 允许用不同 release 的 kphase 修复已安装节点
（默认拒绝，避免半改节点）。
--timeout 限制整轮修复的时长（0 表示不限制），超时后当前 phase 中断并返回错误。`

// newNodeRepairCmd 实现 `kphase node repair`：只修复已安装节点。
func newNodeRepairCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		only         []string
		rebind       bool
		diff         bool
		exitCode     bool
		timeout      time.Duration
		allowRelease bool
		masters      []string
	)
	cmd := &cobra.Command{
		Use:   "repair",
		Short: "幂等重跑已安装节点的安装 phase",
		Long:  repairLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if diff && len(only) > 0 {
				return fmt.Errorf("--diff 与 --only 不能同时使用：--diff 永远比较整机受管文件")
			}
			if exitCode && !diff {
				return fmt.Errorf("--exit-code 只能与 --diff 一起使用")
			}
			// --diff 本身就是只读的；与 --dry-run 同用时 dry-run 会在执行 diff 之前
			// 短路，用户以为看到了差异，实际什么都没比较。
			if diff && opts.DryRun {
				return fmt.Errorf("--diff 本身只读、不写入，不要再与 --dry-run 同用")
			}
			cluster, err := opts.LoadCluster()
			if err != nil {
				return err
			}
			if len(masters) > 0 {
				if err := clusterconfig.ApplyMasters(cluster, masters); err != nil {
					return err
				}
			}
			if err := checkRepairConfigDigest(cmd, opts, cluster); err != nil {
				return err
			}
			result, ran, err := installopts.RunInstall(cmd, opts, cluster, nil, false, installpkg.ActionSync, only,
				func(io *installpkg.Options) error {
					io.RebindIdentity = rebind
					io.Diff = diff
					io.DiffExitCode = exitCode
					io.Timeout = timeout
					io.AllowReleaseMismatch = allowRelease
					return nil
				})
			if err != nil {
				return err
			}
			if !ran {
				return nil
			}
			if !diff && len(only) == 0 {
				// master 的 repair 可能通过 -f/--masters 带来了新 master；把 topology
				// 也收敛一次，避免后续 token create 拿到旧的 master 列表。
				if host, ok := cluster.Cluster.Hosts.FindHost(opts.Node); ok && host.IsMaster() {
					if client, clientErr := utils.InstallClient(opts); clientErr == nil {
						if topoErr := clusterops.PublishTopology(cmd.Context(), client, cluster); topoErr != nil {
							opts.ReporterOrDiscard().Warnf("更新集群 topology 失败：%v；下一次 master repair 会重试", topoErr)
						}
					}
				}
			}
			opts.Reporter.Result(true, "节点修复完成（执行 %d 个 phase）", len(result.Summary.Applied()))
			return nil
		},
	}
	cmd = options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.DryRunFlag|options.KubeconfigFlag|options.APIEndpointFlag|options.DataDirFlag))
	cmd.Flags().StringSliceVar(&only, "only", nil, "只执行这些 phase（逗号分隔），例如 --only local-proxy")
	cmd.Flags().StringSliceVar(&masters, "masters", nil, "显式更新 master 地址：name=address，可重复；只增改不删除")
	cmd.Flags().BoolVar(&rebind, "rebind-identity", false, "允许 --node 改写本机已有的节点身份（改名迁移）")
	cmd.Flags().BoolVar(&diff, "diff", false, "只打印受管文件与期望状态的差异，不做变更")
	cmd.Flags().BoolVar(&exitCode, "exit-code", false, "与 --diff 同用：发现差异时返回非 0")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "整轮修复的最长时长（0 表示不限制）")
	cmd.Flags().BoolVar(&allowRelease, "allow-release-mismatch", false, "允许用不同 release 的 kphase 修复已安装节点")
	return cmd
}

// checkRepairConfigDigest 在 repair 前比较 cluster.yaml 的共享字段和集群
// 发布的摘要。worker 不一致必须停下，否则会把另一份 network/images 真正写进
// 本机 phase；master 允许继续并用随后的 cluster-init 发布新摘要。
func checkRepairConfigDigest(cmd *cobra.Command, opts *options.GlobalOptions, cluster *clusterconfig.Cluster) error {
	client, err := utils.InstallClient(opts)
	if err != nil {
		return nil // 无凭据/安装未完成时由后续 phase 给出原有错误
	}
	digests, err := clusterops.ReadConfigDigests(cmd.Context(), client)
	if err != nil {
		opts.ReporterOrDiscard().Warnf("无法读取集群共享配置摘要，跳过漂移检查：%v", err)
		return nil
	}
	if digests.Shared == "" {
		opts.ReporterOrDiscard().Warnf("集群尚未发布 sharedConfigDigest；请先在 master 上执行 node repair")
		return nil
	}
	isMaster := false
	if installed, err := (&identity.Store{Dir: opts.Paths().Kphase()}).Load(); err == nil && installed != nil {
		for _, role := range installed.Roles {
			if role == clusterconfig.RoleMaster {
				isMaster = true
				break
			}
		}
	}
	drift, err := clusterops.CompareConfigDigests(cluster, digests, isMaster)
	if err != nil {
		opts.ReporterOrDiscard().Warnf("比较共享配置摘要失败：%v", err)
		return nil
	}
	if len(drift) == 0 {
		return nil
	}
	if isMaster {
		opts.ReporterOrDiscard().Warnf("cluster.yaml 与集群发布摘要不一致，继续 repair 并由 cluster-init 发布新摘要：%s", strings.Join(drift, "；"))
		return nil
	}
	return fmt.Errorf("cluster.yaml 与集群发布的共享配置不一致：%s；请同步 cluster.yaml，并先让 master 用同一份共享配置完成 repair",
		strings.Join(drift, "；"))
}
