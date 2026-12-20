package cert

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/certrenew"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	"github.com/onmk613/kphase/internal/constants"
)

// certDuration 是 --warn-before 的 pflag 值：接受 Go duration（720h）或
// “天”后缀（30d）。
type certDuration struct{ d time.Duration }

func (v *certDuration) String() string {
	if v == nil || v.d == 0 {
		return ""
	}
	return v.d.String()
}

func (v *certDuration) Set(s string) error {
	d, err := parseDurationFlag(s, 0)
	if err != nil {
		return err
	}
	v.d = d
	return nil
}

func (v *certDuration) Type() string { return "duration" }

// renderCertStatuses 渲染证书有效期扫描结果。
// 结果已按证书身份聚合：USED BY 列说明这张证书被多少 kubeconfig 引用；
// kubeconfig 引用与期望不一致的条目单独成行，并在表格下方给出原因。
func renderCertStatuses(statuses []certrenew.CertStatus) string {
	if len(statuses) == 0 {
		return "No certificates found (checked <root>/etc/kubernetes/pki, etcd PKI, and kubeconfig)\n"
	}
	rows := make([][]string, 0, len(statuses))
	for _, status := range statuses {
		state := "ok"
		switch {
		case status.Error != "":
			state = "error: " + status.Error
		case status.Mismatch != "":
			state = "mismatch"
		case status.Expired:
			state = "expired"
		case status.Warn:
			state = "warn"
		}
		rows = append(rows, []string{
			status.Source,
			status.Path,
			status.CommonName,
			status.NotAfter.UTC().Format("2006-01-02"),
			certrenew.FormatRemaining(status),
			state,
			usedBy(status.Kubeconfigs),
		})
	}
	out := term.Table([]string{"SOURCE", "PATH", "CN", "NOT AFTER", "REMAINING", "STATUS", "USED BY"}, rows)
	for _, status := range statuses {
		if status.Mismatch != "" {
			out += fmt.Sprintf("  Mismatch: %s: %s\n", status.Path, status.Mismatch)
		}
	}
	return out
}

// usedBy 把引用证书的 kubeconfig 压缩成表格里可读的一列。
func usedBy(kubeconfigs []string) string {
	switch len(kubeconfigs) {
	case 0:
		return "-"
	case 1:
		return filepath.Base(kubeconfigs[0])
	case 2:
		return filepath.Base(kubeconfigs[0]) + "," + filepath.Base(kubeconfigs[1])
	default:
		return fmt.Sprintf("%d kubeconfigs", len(kubeconfigs))
	}
}

// certStatusError 在证书过期、无法解析或与 kubeconfig 引用不一致时返回非 nil 错误。
func certStatusError(statuses []certrenew.CertStatus) error {
	var expired, broken, mismatch []string
	for _, status := range statuses {
		if status.Expired {
			expired = append(expired, status.Path)
		}
		if status.Error != "" {
			broken = append(broken, status.Path)
		}
		if status.Mismatch != "" {
			mismatch = append(mismatch, status.Path)
		}
	}
	switch {
	case len(expired) > 0:
		return fmt.Errorf("%d certificates have expired: %s", len(expired), strings.Join(expired, ", "))
	case len(broken) > 0:
		return fmt.Errorf("%d certificates could not be parsed: %s", len(broken), strings.Join(broken, ", "))
	case len(mismatch) > 0:
		return fmt.Errorf("%d certificates do not match their kubeconfig references: %s", len(mismatch), strings.Join(mismatch, ", "))
	}
	return nil
}

// checkLong 是 `kphase cert check-expiration` 的帮助说明。
const checkLong = `Read-only scan of this host's certificates showing remaining validity.

Results are aggregated by certificate identity: the same CA referenced by multiple kubeconfigs appears on one row,
and the USED BY column counts the references. When a kubeconfig reference does not match what kphase expects
(wrong path, different embedded certificate, different cluster CA), it gets its own row marked "mismatch" with
the reason below the table.

By default certificates expiring within 30 days are marked "warn"; expired, unparseable, or kubeconfig-mismatched
certificates return a non-zero exit code. --fail-on-warn also returns non-zero when a certificate enters the renewal
window, which is useful for cron/monitoring alerts.`

func newCertCheckExpirationCmd(opts *options.GlobalOptions) *cobra.Command {
	var (
		warnBefore certDuration
		failOnWarn bool
	)
	cmd := &cobra.Command{
		Use:   "check-expiration",
		Short: "Check the remaining validity of all component certificates",
		Long:  checkLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			window := warnBefore.d
			if window == 0 {
				window = constants.DefaultCertWarnBefore
			}
			statuses, err := certrenew.CheckExpiration(certrenew.Options{
				Paths:      opts.Paths(),
				WarnBefore: window,
				Report:     opts.Reporter,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if err := utils.Print(out, opts.Output, statuses, func(w io.Writer) error {
				_, err := fmt.Fprint(w, renderCertStatuses(statuses))
				return err
			}); err != nil {
				return err
			}
			if failOnWarn {
				if expiring := certrenew.Expiring(statuses); len(expiring) > 0 {
					return fmt.Errorf("%d certificates are in the renewal window or have expired", len(expiring))
				}
			}
			return certStatusError(statuses)
		},
	}
	cmd.Flags().Var(&warnBefore, "warn-before", "renewal warning window (for example 720h or 30d; default 30 days)")
	cmd.Flags().BoolVar(&failOnWarn, "fail-on-warn", false, "also exit non-zero when certificates enter the warning window")
	return options.Add(cmd, opts, options.OutputFlag|options.DataDirFlag)
}
