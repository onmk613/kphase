package cert

import (
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/cli/term"
	"github.com/onmk613/kphase/internal/cli/utils"
	pkipkg "github.com/onmk613/kphase/internal/pki"
)

// issueResult 是 `kphase cert pki issue` 的输出。
type issueResult struct {
	CertPath    string    `json:"certPath"`
	KeyPath     string    `json:"keyPath"`
	Profile     string    `json:"profile"`
	CommonName  string    `json:"commonName"`
	DNSNames    []string  `json:"dnsNames,omitempty"`
	IPs         []string  `json:"ips,omitempty"`
	NotAfter    time.Time `json:"notAfter"`
	Fingerprint string    `json:"fingerprint"`
}

// issueLong 是 `kphase cert pki issue` 的帮助说明。
const issueLong = `Issue a leaf certificate signed by the CA given with --ca/--ca-key.

profile: server=ServerAuth, client=ClientAuth, peer=both; server/peer require at least one --san.
--cn is required and is also the output file name (<cn>.crt / <cn>.key).
Validity is automatically clamped to the CA expiry, and existing certificates/keys are never overwritten.`

// issueOptions 是 `cert pki issue` 的全部输入。
type issueOptions struct {
	caPath    string
	caKeyPath string
	profile   string
	cn        string
	sans      []string
	orgs      []string
	days      int
	outDir    string
}

func newIssueCmd(opts *options.GlobalOptions) *cobra.Command {
	var o issueOptions
	cmd := &cobra.Command{
		Use:   "issue",
		Short: "Issue a leaf certificate signed by an existing CA",
		Long:  issueLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runIssue(cmd, opts, &o)
		},
	}
	cmd.Flags().StringVar(&o.caPath, "ca", "", "CA certificate path (required)")
	cmd.Flags().StringVar(&o.caKeyPath, "ca-key", "", "CA private key path (required)")
	cmd.Flags().StringVar(&o.profile, "profile", "server", "usage: server|client|peer")
	cmd.Flags().StringVar(&o.cn, "cn", "", "certificate CN (required), also used as the output file base name")
	cmd.Flags().StringSliceVar(&o.sans, "san", nil, "SAN; repeatable/comma-separated; supports DNS and IP")
	cmd.Flags().StringSliceVar(&o.orgs, "organization", nil, "certificate O (repeatable)")
	cmd.Flags().IntVar(&o.days, "days", 365, "validity in days (clamped to the CA expiry)")
	cmd.Flags().StringVar(&o.outDir, "out-dir", ".", "output directory")
	_ = cmd.MarkFlagRequired("ca")
	_ = cmd.MarkFlagRequired("ca-key")
	_ = cmd.MarkFlagRequired("cn")
	return options.Add(cmd, opts, options.OutputFlag)
}

// validate 归一化并校验 flag，顺便补齐 cn/outDir 的默认值。
func (o *issueOptions) validate() ([]string, []net.IP, []x509.ExtKeyUsage, error) {
	o.profile = strings.ToLower(strings.TrimSpace(o.profile))
	if strings.TrimSpace(o.caPath) == "" || strings.TrimSpace(o.caKeyPath) == "" {
		return nil, nil, nil, fmt.Errorf("--ca and --ca-key must be provided together")
	}
	usages, err := profileEKU(o.profile)
	if err != nil {
		return nil, nil, nil, err
	}
	dns, ips, err := parseSANs(o.sans)
	if err != nil {
		return nil, nil, nil, err
	}
	if (o.profile == "server" || o.profile == "peer") && len(dns)+len(ips) == 0 {
		return nil, nil, nil, fmt.Errorf("profile=%s requires at least one --san (modern TLS validates SANs only)", o.profile)
	}
	if strings.ContainsAny(o.cn, "/\\") || o.cn == "." || o.cn == ".." {
		return nil, nil, nil, fmt.Errorf("--cn is used as an output file name and must not contain path separators: %q", o.cn)
	}
	if o.days <= 0 {
		return nil, nil, nil, fmt.Errorf("--days must be a positive integer")
	}
	if o.outDir == "" {
		o.outDir = "."
	}
	return dns, ips, usages, nil
}

// runIssue 是签发命令的编排：校验 → 加载 CA → 计算有效期 → 签发 → 落盘 → 输出。
func runIssue(cmd *cobra.Command, opts *options.GlobalOptions, o *issueOptions) error {
	dns, ips, usages, err := o.validate()
	if err != nil {
		return err
	}
	ca, err := pkipkg.LoadCA(o.caPath, o.caKeyPath)
	if err != nil {
		return fmt.Errorf("failed to load CA: %w", err)
	}
	validity, err := issueValidity(ca, o.days, o.caPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.outDir, 0o700); err != nil {
		return fmt.Errorf("failed to create output directory %s: %w", o.outDir, err)
	}
	certPath := filepath.Join(o.outDir, o.cn+".crt")
	keyPath := filepath.Join(o.outDir, o.cn+".key")
	for _, path := range []string{certPath, keyPath} {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists; move it away or use a different --cn/--out-dir; this command never overwrites existing files", path)
		}
	}
	issued, err := ca.Issue(pkipkg.CertConfig{
		CommonName:    o.cn,
		Organizations: o.orgs,
		DNSNames:      dns,
		IPAddresses:   ips,
		Usages:        usages,
		Validity:      validity,
	})
	if err != nil {
		return fmt.Errorf("failed to issue %s: %w", o.cn, err)
	}
	for _, warning := range issued.Warnings {
		opts.ReporterOrDiscard().Warnf("%s", warning)
	}
	cert, key := issued.Cert, issued.Key
	if err := pkipkg.WriteCertAndKey(certPath, keyPath, cert, key); err != nil {
		return err
	}
	info, err := pkipkg.Inspect(certPath)
	if err != nil {
		return err
	}
	return renderIssueResult(cmd, opts, issueResult{
		CertPath:    certPath,
		KeyPath:     keyPath,
		Profile:     o.profile,
		CommonName:  o.cn,
		DNSNames:    dns,
		IPs:         pkipkg.IPStrings(ips),
		NotAfter:    info[0].NotAfter,
		Fingerprint: info[0].Fingerprint,
	})
}

// issueValidity 把 --days 转换成有效期，并钳制到 CA 到期时间。
func issueValidity(ca *pkipkg.CA, days int, caPath string) (time.Duration, error) {
	remaining := time.Until(ca.Cert.NotAfter)
	if remaining <= 0 {
		return 0, fmt.Errorf("CA %s has expired (%s)", caPath, ca.Cert.NotAfter.UTC().Format(time.RFC3339))
	}
	validity := time.Duration(days) * 24 * time.Hour
	if validity > remaining {
		validity = remaining - time.Minute
		if validity <= 0 {
			validity = remaining
		}
	}
	return validity, nil
}

// profileEKU 把 profile 转换为 ExtKeyUsage。
func profileEKU(profile string) ([]x509.ExtKeyUsage, error) {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", "server":
		return pkipkg.UsageServer, nil
	case "client":
		return pkipkg.UsageClient, nil
	case "peer":
		return pkipkg.UsageServerClient, nil
	default:
		return nil, fmt.Errorf("unknown profile %q (valid: server|client|peer)", profile)
	}
}

// parseSANs 把 --san 拆成 DNS 与 IP；拒绝当前不支持的类型。
func parseSANs(sans []string) ([]string, []net.IP, error) {
	var dns []string
	var ips []net.IP
	for _, raw := range sans {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "uri:") || strings.HasPrefix(s, "email:") {
			return nil, nil, fmt.Errorf("%s SANs are not supported yet (only DNS/IP): %q", strings.SplitN(s, ":", 2)[0], s)
		}
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
			continue
		}
		if strings.ContainsAny(s, " \t") {
			return nil, nil, fmt.Errorf("invalid SAN %q: must not contain whitespace", s)
		}
		dns = append(dns, s)
	}
	return dns, ips, nil
}

// renderIssueResult 渲染签发结果。
func renderIssueResult(cmd *cobra.Command, opts *options.GlobalOptions, res issueResult) error {
	out := cmd.OutOrStdout()
	return utils.Print(out, opts.Output, res, func(w io.Writer) error {
		_, _ = fmt.Fprint(w, term.KeyValues(map[string]string{
			"cert":        res.CertPath,
			"key":         res.KeyPath,
			"profile":     res.Profile,
			"common name": res.CommonName,
			"dns":         strings.Join(res.DNSNames, ","),
			"ips":         strings.Join(res.IPs, ","),
			"not after":   res.NotAfter.UTC().Format("2006-01-02T15:04:05Z"),
			"fingerprint": res.Fingerprint,
		}))
		return nil
	})
}
