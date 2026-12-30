package token

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

// createLong 是 `kphase token create` 的帮助说明。
const createLong = `Issue a short-lived credential for other nodes to join the cluster and print a ready-to-run join command.

Worker credentials are issued by default: only a bootstrap token is created; certificateKey and the certificate bundle are untouched.
Joining as a master requires --role master explicitly; it also rotates certificateKey, re-encrypts and uploads
kube-system/kphase-certs, and invalidates existing master join commands immediately.
Tokens are issued by role and are not bound to a node; node identity and role/labels/taints come from the node's local
cluster.yaml. Every node must join with -f or the default cluster.yaml path.
A master token is only for master joins; run kphase token create again for a worker.

Bootstrap tokens are valid for 2 hours by default (hard cap 24h) and are never written to disk.
An unexpired token of the same role with at least 5 minutes left is reused; expired token entries in cluster-info are pruned before each run.
This command only works on an initialized master with access to the admin kubeconfig.`

func newCreate(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	var (
		role string
		ttl  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Issue a join credential for a role and print the join command",
		Long:  createLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !opts.DryRun && opts.Reporter != nil {
				// stdout 只留 join 命令；计划、告警都走 stderr。
				opts.Reporter.SetProgressToStderr(true)
			}
			joinRole, err := parseRole(role)
			if err != nil {
				return err
			}
			tokenTTL, err := normalizeTTL(ttl)
			if err != nil {
				return err
			}
			cluster, err := opts.LoadCluster()
			if err != nil {
				return err
			}
			if opts.DryRun {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(),
					"Would issue a %s join credential (TTL %s) and print a join command (dry-run; nothing executed)\n",
					joinRole, tokenTTL)
				if joinRole == clusterconfig.RoleMaster {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "A master credential also rotates certificateKey and refreshes kube-system/kphase-certs")
				}
				return nil
			}

			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token create is only for initialized clusters (requires the admin kubeconfig from a master): %w", err)
			}
			// 顺手清理过期/失效 token 留下的 cluster-info 条目；清理失败不阻断签发。
			if pr, err := jointoken.PruneExpired(cmd.Context(), client, time.Now(), false); err != nil {
				opts.ReporterOrDiscard().Warnf("failed to prune cluster-info entries for expired tokens: %v", err)
			} else if len(pr.TokenIDs) > 0 {
				opts.ReporterOrDiscard().Infof("Pruned %d expired/invalid token cluster-info entries (%s)",
					len(pr.TokenIDs), strings.Join(pr.TokenIDs, ", "))
			}
			material, err := jointoken.Issue(cmd.Context(), jointoken.Request{
				Cluster: cluster,
				Paths:   opts.Paths(),
				Client:  client,
				Role:    joinRole,
				TTL:     tokenTTL,
			})
			if err != nil {
				return err
			}
			endpoint := firstJoinEndpoint(cluster)
			if endpoint == "" {
				return fmt.Errorf("cluster.yaml has no usable master address; cannot generate a join command")
			}

			label := "Worker"
			if material.Role == clusterconfig.RoleMaster {
				label = "Master"
			}
			configPath, _ := opts.ClusterConfigPath()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s join command (token valid until %s)\n\n%s\n",
				label,
				material.ExpiresAt.UTC().Format(time.RFC3339),
				formatJoinCommand(endpoint, material, configPath))

			reporter := opts.ReporterOrDiscard()
			if material.Reused {
				reporter.Infof("Reusing unexpired %s token %s (no new cluster-info entry; expiry unchanged: %s)",
					material.Role, material.Token.ID, material.ExpiresAt.UTC().Format(time.RFC3339))
			}
			reporter.Warnf("%s", joinCommandNotes(material))
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", string(clusterconfig.RoleWorker), "role to issue: worker (default) or master")
	cmd.Flags().DurationVar(&ttl, "ttl", constants.DefaultBootstrapTokenTTL, "bootstrap token lifetime (hard cap 24h)")
	return options.Add(cmd, opts,
		options.ConfigFlag|options.KubeconfigFlag|options.DryRunFlag|options.DataDirFlag)
}

// parseRole 把 --role 转成角色；默认 worker，master 必须显式指定。
func parseRole(raw string) (clusterconfig.Role, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(clusterconfig.RoleWorker):
		return clusterconfig.RoleWorker, nil
	case string(clusterconfig.RoleMaster):
		return clusterconfig.RoleMaster, nil
	default:
		return "", fmt.Errorf("--role supports only worker or master (default worker)")
	}
}

// normalizeTTL 把 0 当成默认值，并拒绝负数或超出硬上限的 TTL。
// 规则本身只有 bootstrap.ValidateTTL 一份实现，这里只负责把 flag 名带进错误。
func normalizeTTL(ttl time.Duration) (time.Duration, error) {
	valid, err := bootstrap.ValidateTTL(ttl)
	if err != nil {
		return 0, fmt.Errorf("invalid --ttl: %w", err)
	}
	return valid, nil
}

// formatJoinCommand 渲染一条 join 命令。join 必须读取 cluster.yaml，所以命令
// 总是带 -f；worker 若没有在该文件中登记自己，可在执行时补 --name/--address。
func formatJoinCommand(endpoint string, m *jointoken.Material, configPath string) string {
	// 每行只放一个参数组；长值（CA pin、certificateKey）单独续行，
	// 这样即使 80 列终端也能看清，整段仍可直接复制执行。
	units := [][]string{
		{"  kphase join " + endpoint},
		{"    --token " + m.Token.String()},
	}
	for _, h := range m.CACertHashes {
		units = append(units, []string{"    --discovery-token-ca-cert-hash", "      " + h})
	}
	if m.Role == clusterconfig.RoleMaster {
		units = append(units,
			[]string{"    --control-plane"},
			[]string{"    --certificate-key", "      " + hex.EncodeToString(m.CertificateKey)},
		)
	}
	units = append(units, []string{"    -f " + configPath})
	var lines []string
	for _, unit := range units {
		lines = append(lines, unit...)
	}
	for i := range lines[:len(lines)-1] {
		lines[i] += " \\"
	}
	return strings.Join(lines, "\n")
}

// joinCommandNotes 把 token create 的安全/角色提醒合成一个紧凑的告警块。
// Console 会把续行缩进到正文起始列，避免多条长 warning 抢走 join 命令的注意力。
func joinCommandNotes(m *jointoken.Material) string {
	expires := m.ExpiresAt.UTC().Format(time.RFC3339)
	if m.Role == clusterconfig.RoleMaster {
		return fmt.Sprintf("Master join credential. Only use it for --control-plane joins; "+
			"run `kphase token create` again for a worker.\n"+
			"- certificateKey was rotated: earlier master join commands no longer work (worker commands are unaffected).\n"+
			"- The command contains a plaintext bootstrap token valid until %s; avoid shell history and CI logs when copying it.",
			expires)
	}
	return fmt.Sprintf("The command contains a plaintext bootstrap token valid until %s; avoid shell history and CI logs when copying it.", expires)
}

// firstJoinEndpoint 返回打印 join 命令时使用的入口：
// 优先 controlPlane.endpoint（或 kube-vip VIP），否则按配置顺序取第一台 master。
// 返回值统一规范成 host:port（不带 scheme），缺少端口时按
// controlPlane.apiServer.port 补齐（默认 6443）；
// join 命令因此不会因为省略端口而让人误以为用的是别的端口。
func firstJoinEndpoint(cluster *clusterconfig.Cluster) string {
	if cluster == nil {
		return ""
	}
	port := cluster.APIServerPort()
	if ep, ok := cluster.APIEndpoint(port); ok {
		return strings.TrimPrefix(ep, "https://")
	}
	return ""
}
