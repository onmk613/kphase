package cert

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/certrenew"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/identity"
	"github.com/onmk613/kphase/internal/kubelet"
	"github.com/onmk613/kphase/internal/pki"
)

// certHost 解析本机主机条目。
// 只解析身份，不构建完整 phase 上下文：后者还会计算生效 BOM（带版本覆盖
// 告警）与探测主机 MTU，续期路径用不到这些副作用。
func certHost(opts *options.GlobalOptions, cluster *clusterconfig.Cluster) (*clusterconfig.Host, error) {
	resolver := &identity.Resolver{NodeConfigPath: opts.Paths().NodeConfig()}
	res, err := resolver.Resolve(cluster, "", false)
	if err != nil {
		return nil, err
	}
	return res.Host, nil
}

// certRenewOptions 构造 certrenew 选项与组件重启器。
// validity 为 0 表示不指定：certrenew 先取集群 certValidity，再回退默认有效期。
func certRenewOptions(opts *options.GlobalOptions, certIDs []string, all bool, validity time.Duration) (certrenew.Options, error) {
	out := certrenew.Options{
		Paths:    opts.Paths(),
		Force:    all,
		DryRun:   opts.DryRun,
		Report:   opts.Reporter,
		Validity: validity,
	}
	for _, name := range certIDs {
		leaf, ok := pki.DefaultCatalogue.FindLeaf(name)
		if !ok {
			return out, fmt.Errorf("未知证书 %q；可用 --cert 指定 catalogue ID 或证书文件名", name)
		}
		out.CertIDs = append(out.CertIDs, string(leaf.ID))
	}
	cluster, err := opts.LoadCluster()
	if err != nil {
		// 没有 cluster.yaml 也要能续期（有效期用默认值）：这是应急路径。
		opts.Reporter.Warnf("%v；将使用默认证书有效期 %s", err, constants.DefaultCertTTL)
	} else {
		out.Cluster = cluster
		host, hostErr := certHost(opts, cluster)
		switch {
		case hostErr != nil:
			// 解析不出本机条目时无法确认是否 master：只告警、不阻断——续期是应急路径，
			// 真正的保护是"没有 CA 私钥就会失败"。
			opts.Reporter.Warnf("无法确定本机在集群配置中的条目，跳过 master 角色校验: %v", hostErr)
		case host != nil && !host.IsMaster():
			return out, fmt.Errorf("cert renew 只能在 master 上执行（需要 CA 私钥）；worker 上的 kube-router 等组件使用 ServiceAccount token，不需要证书")
		default:
			out.Host = host
		}
	}
	// 没有 cluster.yaml 的应急路径也要能续期：控制面走 systemctl，代理走静态 Pod 注解。
	apiServerPort := constants.APIServerPort
	if out.Cluster != nil {
		apiServerPort = out.Cluster.APIServerPort()
	}
	out.Restarter = newComponentRestarter(opts, apiServerPort)
	return out, nil
}

// newComponentRestarter 构造重启器。
func newComponentRestarter(opts *options.GlobalOptions, apiServerPort int) certrenew.Restarter {
	return &componentRestarter{
		paths:         opts.Paths(),
		apiServerPort: apiServerPort,
		systemctl:     kubelet.NewExecRunner(),
	}
}

// renderRenewReport 渲染本机续期报告。
func renderRenewReport(cmd *cobra.Command, opts *options.GlobalOptions, report *certrenew.Report) error {
	out := cmd.OutOrStdout()
	return utils.Print(out, opts.Output, report, func(w io.Writer) error {
		_, _ = fmt.Fprint(w, term.KeyValues(map[string]string{
			"node":      report.Node,
			"renewed":   fmt.Sprintf("%d", report.Renewed),
			"skipped":   fmt.Sprintf("%d", report.Skipped),
			"failed":    fmt.Sprintf("%d", report.Failed),
			"dry-run":   fmt.Sprintf("%t", report.DryRun),
			"restarted": strings.Join(report.Restarted, ","),
		}))
		rows := make([][]string, 0, len(report.Results))
		for _, r := range report.Results {
			state := "skipped"
			switch {
			case r.Error != "":
				state = "failed"
			case r.Renewed:
				state = "renewed"
			}
			note := r.Skipped + r.Error
			if len(r.Warnings) > 0 {
				note += strings.Join(r.Warnings, "；")
			}
			rows = append(rows, []string{
				r.Name,
				r.CommonName,
				formatExpiry(r.OldNotAfter),
				formatExpiry(r.NewNotAfter),
				state,
				note,
			})
		}
		_, _ = fmt.Fprint(w, term.Table([]string{"NAME", "CN", "OLD EXPIRY", "NEW EXPIRY", "STATE", "NOTE"}, rows))
		for _, note := range report.Notes {
			_, _ = fmt.Fprintf(w, "  说明：%s\n", note)
		}
		return nil
	})
}

// formatExpiry 渲染可能为 nil 的到期时间（证书不可解析时旧到期时间未知）。
func formatExpiry(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

// renewLong 是 `kphase cert renew` 的帮助说明；可用证书 ID 见 --cert 的 flag 说明。
const renewLong = `重新签发本机叶子证书并滚动重启相应组件。

必须在持有 CA 私钥的 master 上执行；CA 与 ServiceAccount 密钥不变。
默认只重签 30 天内到期或已过期的证书；--all 重签全部证书。
-y/--assume-yes 只跳过交互确认，不改变续期范围。
--validity 指定重签后的有效期（默认取集群 certValidity，否则 1 年）；
超过 CA 剩余有效期时会钳制到 CA 到期时间，并在输出里告警。

本命令保留原证书的 SAN；修改 controlPlane.certSANs / externalEndpoints 后
请执行 kphase node repair（master 的 certs phase 会按新配置重签并重启）。`

func newCertRenewCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		certIDs  []string
		all      bool
		validity certDuration
	)
	cmd := &cobra.Command{
		Use:   "renew",
		Short: "续期本机证书并重启相应组件",
		Long:  renewLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			renewOpts, err := certRenewOptions(opts, certIDs, all, validity.d)
			if err != nil {
				return err
			}
			// 确认提示写 stderr：--output json 时 stdout 必须只有 JSON。
			if err := utils.ConfirmOrCancel(cmd.InOrStdin(), cmd.ErrOrStderr(),
				opts.AssumeYes, opts.DryRun, "确定续期证书并重启组件？"); err != nil {
				return err
			}
			lk, err := opts.LockForWrite()
			if err != nil {
				return err
			}
			defer func() { _ = lk.Close() }()
			report, err := certrenew.Local(cmd.Context(), renewOpts)
			if report != nil {
				if renderErr := renderRenewReport(cmd, opts, report); renderErr != nil {
					return renderErr
				}
			}
			return err
		},
	}
	cmd.Flags().StringSliceVar(&certIDs, "cert", nil, "只续期指定证书（可重复/逗号分隔，如 apiserver,etcd-server）")
	cmd.Flags().BoolVar(&all, "all", false, "重签全部证书（默认只重签 30 天内到期或已过期的）")
	cmd.Flags().Var(&validity, "validity", "重签后的有效期（如 8760h 或 365d；默认取集群 certValidity，否则 1 年；超过 CA 剩余有效期时钳制到 CA 到期时间）")
	return options.RequireRoot(options.Add(cmd, opts,
		options.ConfigFlag|options.OutputFlag|options.AssumeYesFlag|options.DryRunFlag|options.DataDirFlag))
}
