package join

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/cli/installopts"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/clusterops"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	installpkg "github.com/onmk613/kphase/internal/install"
	"github.com/onmk613/kphase/internal/join/certs"
)

// joinLong 是 `kphase join` 的帮助说明。
const joinLong = `以加入者身份安装本节点。

加入前本机必须有一份 cluster.yaml（-f 或默认路径）。master 必须预先在
cluster.hosts 中定义且带 master 角色；worker 可以未登记：
  kphase join 10.0.0.1:6443 --token abcdef.0123456789abcdef \
    --discovery-token-ca-cert-hash sha256:... -f /usr/local/kphase/cluster.yaml \
    --name w1 --address 10.0.0.21

worker 的现有 host 按 --name/--address 或本机地址匹配；两者都没给、地址也未
匹配时，会按本机 hostname 与首个候选地址生成默认 worker 身份。角色、nodeName、
labels、taints 等只来自 cluster.yaml，join 不再接受覆盖这些值的参数。

master 加入还需要 --control-plane 与 --certificate-key 解密 kube-system/kphase-certs。
bootstrap token 默认 2 小时有效期（硬上限 24 小时）；过期后在 master 上重新执行
kphase token create。`

// New 返回 `kphase join` 命令（以加入者身份安装本机）。
func New(opts *options.GlobalOptions) *cobra.Command {
	var (
		token              string
		tokenFile          string
		caCertHashes       []string
		skipCAVerify       bool
		controlPlane       bool
		certificateKey     string
		certificateKeyFile string
		replacePKI         bool
		id                 identityFlags
	)
	cmd := &cobra.Command{
		Use:   "join [api-server-endpoint]",
		Short: "以加入者身份安装本节点",
		Long:  joinLong,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			endpoint := ""
			if len(args) == 1 {
				endpoint = strings.TrimSpace(args[0])
			}

			if token != "" && tokenFile != "" {
				return fmt.Errorf("--token 与 --token-file 只能给一个")
			}
			if certificateKey != "" && certificateKeyFile != "" {
				return fmt.Errorf("--certificate-key 与 --certificate-key-file 只能给一个")
			}
			if token == "" && tokenFile != "" {
				data, err := os.ReadFile(tokenFile)
				if err != nil {
					return fmt.Errorf("读取 --token-file %s 失败: %w", tokenFile, err)
				}
				token = strings.TrimSpace(string(data))
			}
			if certificateKey == "" && certificateKeyFile != "" {
				data, err := os.ReadFile(certificateKeyFile)
				if err != nil {
					return fmt.Errorf("读取 --certificate-key-file %s 失败: %w", certificateKeyFile, err)
				}
				certificateKey = strings.TrimSpace(string(data))
			}
			if token == "" {
				return fmt.Errorf("加入集群需要 --token 或 --token-file；" +
					"如果这是第一台 master，请先执行 kphase init")
			}
			join, err := buildJoinSecret(token, endpoint, caCertHashes, skipCAVerify, controlPlane, certificateKey)
			if err != nil {
				return err
			}
			if name := strings.TrimSpace(id.name); name != "" && opts.Node != "" && opts.Node != name {
				return fmt.Errorf("--node %q 与 --name %q 不一致", opts.Node, name)
			}
			cluster, err := loadClusterForJoin(opts, join, id)
			if err != nil {
				return err
			}
			if skipCAVerify && opts.Reporter != nil {
				opts.Reporter.Warnf("已跳过 --discovery-token-ca-cert-hash 校验：首跳只依赖 JWS，存在中间人风险")
			}
			_, _, err = installopts.RunInstall(cmd, opts, cluster, join, false, installpkg.ActionJoin, nil,
				func(io *installpkg.Options) error {
					io.ReplacePKI = replacePKI
					io.PreferredEndpoint = endpoint
					return nil
				})
			if err != nil {
				return err
			}
			if controlPlane && !opts.DryRun {
				// master join 成功后把本机合并进集群 topology；这样之后在任意
				// master 上 token create 都能拿到完整 master 列表。
				if client, clientErr := utils.InstallClient(opts); clientErr != nil {
					opts.ReporterOrDiscard().Warnf("master 已加入，但读取 admin 凭据失败，未能更新 topology：%v", clientErr)
				} else if topoErr := clusterops.PublishTopology(cmd.Context(), client, cluster); topoErr != nil {
					opts.ReporterOrDiscard().Warnf("master 已加入，但更新集群 topology 失败：%v；请在本机执行 node repair 重试", topoErr)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "bootstrap token，格式 <6 位 id>.<16 位 secret>")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "从文件读取 bootstrap token（避免出现在 argv//proc）")
	cmd.Flags().StringSliceVar(&caCertHashes, "discovery-token-ca-cert-hash", nil,
		"CA 公钥 pin，格式 sha256:<hex>，可重复")
	cmd.Flags().BoolVar(&skipCAVerify, "discovery-token-unsafe-skip-ca-verification", false,
		"跳过 CA pin 校验（不推荐；仅在无法提前获取 hash 时使用）")
	cmd.Flags().BoolVar(&controlPlane, "control-plane", false, "以 master/control-plane 身份加入")
	cmd.Flags().StringVar(&certificateKey, "certificate-key", "", "master 证书包解密 key（64 位 hex）")
	cmd.Flags().StringVar(&certificateKeyFile, "certificate-key-file", "", "从文件读取 certificate-key（避免出现在 argv//proc）")
	cmd.Flags().BoolVar(&replacePKI, "replace-pki", false, "允许用集群证书包覆盖本机已有且不同的 CA 私钥")
	cmd.Flags().StringVar(&id.name, "name", "", "未在 cluster.hosts 中登记的 worker 的配置身份 Host.Name")
	cmd.Flags().StringVar(&id.address, "address", "", "未在 cluster.hosts 中登记的 worker 的节点地址")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.NodeFlag|options.AllowAddressMismatchFlag|options.DryRunFlag|options.WaitFlag|options.DataDirFlag))
}

// buildJoinSecret 把命令行参数转成 JoinSecret。
func buildJoinSecret(rawToken, endpoint string, hashes []string, skipCAVerify, controlPlane bool, certificateKey string) (*clusterconfig.JoinSecret, error) {
	token, err := bootstrap.ParseToken(strings.TrimSpace(rawToken))
	if err != nil {
		return nil, fmt.Errorf("--token 无效: %w", err)
	}
	role := clusterconfig.RoleWorker
	if controlPlane {
		role = clusterconfig.RoleMaster
	}
	key, err := normalizeCertificateKey(certificateKey)
	if err != nil {
		return nil, err
	}
	switch {
	case role == clusterconfig.RoleMaster && key == "":
		return nil, fmt.Errorf("master 加入需要 --certificate-key（64 位 hex）")
	case role == clusterconfig.RoleWorker && key != "":
		return nil, fmt.Errorf("worker 加入不能使用 --certificate-key：只有 master 需要解密证书包")
	}
	if len(hashes) == 0 && !skipCAVerify {
		return nil, fmt.Errorf("必须提供 --discovery-token-ca-cert-hash，" +
			"或显式使用 --discovery-token-unsafe-skip-ca-verification")
	}
	for i, h := range hashes {
		h = strings.TrimSpace(h)
		if !strings.HasPrefix(strings.ToLower(h), "sha256:") {
			return nil, fmt.Errorf("--discovery-token-ca-cert-hash 必须是 sha256:<hex> 格式，第 %d 个是 %q", i+1, h)
		}
		hashes[i] = h
	}
	if strings.HasPrefix(strings.ToLower(endpoint), "http://") {
		return nil, fmt.Errorf("拒绝使用明文 http:// 端点 %q 加入：引导令牌会以明文传输", endpoint)
	}
	join := &clusterconfig.JoinSecret{
		Role:           role,
		Token:          token.String(),
		CertificateKey: key,
		CACertHashes:   hashes,
	}
	if endpoint != "" {
		join.DiscoveryEndpoints = []string{endpoint}
	}
	return join, nil
}

// normalizeCertificateKey 把 hex certificate-key 转成 JoinSecret 使用的 base64。
func normalizeCertificateKey(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if b, err := hex.DecodeString(raw); err == nil && len(b) == certs.KeySize {
		return base64.StdEncoding.EncodeToString(b), nil
	}
	return "", fmt.Errorf("--certificate-key 必须是 %d 位 hex", certs.KeySize*2)
}
