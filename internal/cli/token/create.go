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
	"github.com/onmk613/kphase/internal/discovery"
	jointoken "github.com/onmk613/kphase/internal/join/token"
)

// createLong 是 `kphase token create` 的帮助说明。
const createLong = `签发其他节点加入集群所需的短期凭证，并打印一条可直接执行的 join 命令。

默认签发 worker 凭证：只创建 bootstrap token，不碰 certificateKey 和证书包。
master 加入必须显式指定 --role master；它会同时轮换 certificateKey，
重新加密并上传 kube-system/kphase-certs，已有的 master join 命令随即失效。
token 只按角色签发，不绑定节点；节点身份和 role/labels/taints 都来自节点本地
的 cluster.yaml。每个节点 join 时必须带 -f 或使用默认路径的 cluster.yaml。
master token 仅用于 master 加入；需要 worker 请重新执行 kphase token create。

bootstrap token 默认 2 小时内有效（硬上限 24h），凭证不落盘。
未过期、距离到期至少 5 分钟且角色相同的 token 会被复用；每次执行前会清理过期 token 的 cluster-info 条目。
该命令只能在已初始化、能读取 admin kubeconfig 的 master 上执行。`

func newCreate(opts *options.GlobalOptions, newClient clusterClientFunc) *cobra.Command {
	var (
		role string
		ttl  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "签发指定角色的 join 凭证并打印 join 命令",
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
					"将以 %s 身份签发 join 凭证（TTL %s），并打印一条 join 命令（dry-run 未执行）\n",
					joinRole, tokenTTL)
				if joinRole == clusterconfig.RoleMaster {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "master 凭证还会轮换 certificateKey 并刷新 kube-system/kphase-certs")
				}
				return nil
			}

			client, err := newClient(opts)
			if err != nil {
				return fmt.Errorf("token create 只用于已初始化的集群（需要 master 上的 admin kubeconfig）: %w", err)
			}
			// 顺手清理过期/失效 token 留下的 cluster-info 条目；清理失败不阻断签发。
			if pr, err := jointoken.PruneExpired(cmd.Context(), client, time.Now(), false); err != nil {
				opts.ReporterOrDiscard().Warnf("清理过期 token 的 cluster-info 条目失败：%v", err)
			} else if len(pr.TokenIDs) > 0 {
				opts.ReporterOrDiscard().Infof("已清理 %d 个过期/失效 token 的 cluster-info 条目（%s）",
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
				return fmt.Errorf("cluster.yaml 里没有可用的 master 地址，无法生成 join 命令")
			}

			label := "Worker"
			if material.Role == clusterconfig.RoleMaster {
				label = "Master"
			}
			configPath, _ := opts.ClusterConfigPath()
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s join command (token valid until %s):\n  %s\n",
				label,
				material.ExpiresAt.UTC().Format(time.RFC3339),
				formatJoinCommand(endpoint, material, configPath))

			reporter := opts.ReporterOrDiscard()
			if material.Reused {
				reporter.Infof("复用未过期的 %s token %s（不新增 cluster-info 条目；到期时间不变：%s）",
					material.Role, material.Token.ID, material.ExpiresAt.UTC().Format(time.RFC3339))
			}
			suffix := ""
			if material.Role == clusterconfig.RoleMaster {
				suffix = " 与 certificateKey"
				reporter.Warnf("已轮换 certificateKey：之前签发的 master join 命令立即失效；worker 命令不受影响")
				reporter.Warnf("master token 仅用于 master 加入：不要用同一 token 以 worker 身份 join" +
					"（该 token 属 master 引导组并带证书包读取权限）。需要 worker 请重新执行 kphase token create")
			}
			reporter.Warnf("join 命令含明文 bootstrap token%s；令牌 %s 前有效，复制时注意 shell history 与 CI 日志",
				suffix, material.ExpiresAt.UTC().Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", string(clusterconfig.RoleWorker), "签发角色：worker（默认）或 master")
	cmd.Flags().DurationVar(&ttl, "ttl", constants.DefaultBootstrapTokenTTL, "bootstrap token 有效期（硬上限 24h）")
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
		return "", fmt.Errorf("--role 只支持 worker 或 master（默认 worker）")
	}
}

// normalizeTTL 把 0 当成默认值，并拒绝负数或超出硬上限的 TTL。
// 规则本身只有 bootstrap.ValidateTTL 一份实现，这里只负责把 flag 名带进错误。
func normalizeTTL(ttl time.Duration) (time.Duration, error) {
	valid, err := bootstrap.ValidateTTL(ttl)
	if err != nil {
		return 0, fmt.Errorf("--ttl 无效: %w", err)
	}
	return valid, nil
}

// formatJoinCommand 渲染一条 join 命令。join 必须读取 cluster.yaml，所以命令
// 总是带 -f；worker 若没有在该文件中登记自己，可在执行时补 --name/--address。
func formatJoinCommand(endpoint string, m *jointoken.Material, configPath string) string {
	parts := []string{"kphase", "join", endpoint, "--token", m.Token.String()}
	for _, h := range m.CACertHashes {
		parts = append(parts, "--discovery-token-ca-cert-hash", h)
	}
	if m.Role == clusterconfig.RoleMaster {
		parts = append(parts, "--control-plane", "--certificate-key", hex.EncodeToString(m.CertificateKey))
	}
	parts = append(parts, "-f", configPath)
	return strings.Join(parts, " ")
}

// firstJoinEndpoint 返回打印 join 命令时使用的第一个入口：
// 优先 externalEndpoints（VIP/DNS），否则按配置顺序取第一台 master。
// 返回值统一规范成 host:port（不带 scheme），缺少端口时按
// controlPlane.apiServer.port 补齐（默认 6443）；
// join 命令因此不会因为省略端口而让人误以为用的是别的端口。
func firstJoinEndpoint(cluster *clusterconfig.Cluster) string {
	if cluster == nil {
		return ""
	}
	port := cluster.APIServerPort()
	if ep, ok := cluster.ExternalEndpointsAPIEndpoint(port); ok {
		return strings.TrimPrefix(ep, "https://")
	}
	for _, raw := range discovery.MasterEndpoints(cluster) {
		if ep, ok := clusterconfig.NormalizeEndpoint(raw, port); ok {
			return strings.TrimPrefix(ep, "https://")
		}
	}
	return ""
}
