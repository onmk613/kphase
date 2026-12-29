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
const repairLong = `Idempotently re-run the full phase list for an installed node; use this to recover from an interrupted installation.

Does not determine init/join, read the join secret, or probe the cluster; an uninstalled node (no node.yaml)
is rejected, use kphase init or kphase join instead.

--only runs only the listed phases (comma-separated; order follows the plan, not the command line).
Use it for a local follow-up after the dependent state is already converged. Changing controlPlane.endpoint/kubeVip
requires a full repair (certs, kubeconfig, cluster-init, control-plane-vip, and every worker's kubelet).
--only accepts only phases in this host's plan; it is not supported by init/join.

--masters name=address explicitly updates the master list (repeatable; only adds or changes entries, never removes).
Use it when there is no cluster.yaml and the local configuration must include the updated master list.

--diff is read-only: render this host's desired state and compare it with disk, printing missing/content/orphan/mode
differences (Secrets report state only, never content); nothing is written. Cannot be combined with --only.
--exit-code with --diff: exit non-zero when differences are found, useful for CI.
--allow-release-mismatch allows repairing an installed node with a kphase binary from a different release
(refused by default, so a node is never left half-updated).
--timeout limits the duration of the whole repair (0 means no limit); on expiry the current phase is interrupted and an error is returned.`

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
		Short: "Idempotently re-run the installation phases for an installed node",
		Long:  repairLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if diff && len(only) > 0 {
				return fmt.Errorf("--diff and --only cannot be used together: --diff always compares all managed files on this host")
			}
			if exitCode && !diff {
				return fmt.Errorf("--exit-code can only be used with --diff")
			}
			// --diff 本身就是只读的；与 --dry-run 同用时 dry-run 会在执行 diff 之前
			// 短路，用户以为看到了差异，实际什么都没比较。
			if diff && opts.DryRun {
				return fmt.Errorf("--diff is already read-only and writes nothing; do not combine it with --dry-run")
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
							opts.ReporterOrDiscard().Warnf("failed to update cluster topology: %v; the next repair on a master will retry", topoErr)
						}
					}
				}
			}
			opts.Reporter.Result(true, "Node repair complete (%d phases applied)", len(result.Summary.Applied()))
			return nil
		},
	}
	cmd = options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.DryRunFlag|options.KubeconfigFlag|options.APIEndpointFlag|options.DataDirFlag))
	cmd.Flags().StringSliceVar(&only, "only", nil, "run only these phases (comma-separated)")
	cmd.Flags().StringSliceVar(&masters, "masters", nil, "explicitly update master addresses as name=address; repeatable; only adds or updates, never removes")
	cmd.Flags().BoolVar(&rebind, "rebind-identity", false, "allow --node to change this host's existing node identity (rename migration)")
	cmd.Flags().BoolVar(&diff, "diff", false, "print differences between managed files and desired state without making changes")
	cmd.Flags().BoolVar(&exitCode, "exit-code", false, "with --diff: exit non-zero when differences are found")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "maximum duration of the whole repair (0 means no limit)")
	cmd.Flags().BoolVar(&allowRelease, "allow-release-mismatch", false, "allow repairing an installed node with kphase from a different release")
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
		opts.ReporterOrDiscard().Warnf("failed to read the cluster shared config digest; skipping drift check: %v", err)
		return nil
	}
	if digests.Shared == "" {
		opts.ReporterOrDiscard().Warnf("the cluster has not published sharedConfigDigest yet; run node repair on a master first")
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
		opts.ReporterOrDiscard().Warnf("failed to compare shared config digests: %v", err)
		return nil
	}
	if len(drift) == 0 {
		return nil
	}
	if isMaster {
		opts.ReporterOrDiscard().Warnf("cluster.yaml differs from the cluster's published digest; continuing repair and cluster-init will publish a new digest: %s", strings.Join(drift, "; "))
		return nil
	}
	return fmt.Errorf("cluster.yaml differs from the cluster's published shared configuration: %s; sync cluster.yaml and first complete repair on a master with the same shared configuration",
		strings.Join(drift, "; "))
}
