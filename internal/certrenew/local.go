package certrenew

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/pki"
)

// certNames 返回 catalogue 中的证书 ID 列表，便于错误提示。
func certNames() string {
	names := make([]string, 0, len(pki.DefaultCatalogue.AllLeaves()))
	for _, leaf := range pki.DefaultCatalogue.AllLeaves() {
		names = append(names, string(leaf.ID))
	}
	return strings.Join(names, ", ")
}

// caRef 是一个已加载的证书颁发机构。
type caRef struct {
	// Name 是 CA 名称（kubernetes-ca、front-proxy-ca、etcd-ca 等）。
	Name string
	// CertPath 是 CA 证书路径。
	CertPath string
	// CA 是已加载的颁发机构。
	CA *pki.CA
}

// fingerprintOfCertFile 读取证书文件并返回其中第一张证书的指纹。
// 读不到或解析失败时返回空串：调用方据此判断“CA 文件已经不可用”。
func fingerprintOfCertFile(path string) string {
	// pki 只提供原语；吞错返回空串是本包的选择（指纹基线缺失会让
	// 后续“CA 不能变”校验自然失败，不会静默放过）。
	sum, _ := pki.FingerprintOfPEMFile(path)
	return sum
}

// loadCAs 加载本机存在的所有 CA。
// worker 上没有 CA 私钥：它的叶子证书由 master 签发（TLS bootstrap 自动轮换），
// 因此 Local 在 worker 上会明确返回"本机没有 CA"的错误，而不是静默成功。
func loadCAs(paths constants.Paths) ([]caRef, error) {
	var out []caRef
	for _, a := range pki.DefaultCatalogue.Authorities {
		certPath, keyPath := a.Paths(paths)
		if !pki.FileExists(certPath) || !pki.FileExists(keyPath) {
			continue
		}
		ca, err := pki.LoadCA(certPath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA %s: %w", certPath, err)
		}
		out = append(out, caRef{Name: a.CN(), CertPath: certPath, CA: ca})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no CA private key on this host (%s does not exist); cannot renew. "+
			"Worker client certificates are rotated automatically by TLS bootstrap, and server certificates are issued by the master", paths.PKI())
	}
	return out, nil
}

// Local 用现有 CA 重签本机的叶子证书。
// 默认只重签已进入续期窗口（默认 30 天）或已过期的证书；Force 时全部重签。
// 重签保留原证书的主题、SAN 与扩展密钥用途，CA 与 ServiceAccount 密钥不变；
// 之后通过注入的 Restarter 重启受影响的组件。
func Local(ctx context.Context, opts Options) (*Report, error) {
	cas, err := loadCAs(opts.Paths)
	if err != nil {
		return nil, err
	}
	report, before := newLocalReport(opts, cas)
	selected, err := selectLeafIDs(opts)
	if err != nil {
		return nil, err
	}
	restart, err := pendingRestarts(opts, report)
	if err != nil {
		return nil, err
	}
	renewSelected(report, opts, cas, selected, restart)
	// CA 指纹必须与续期前一致：续期绝不能悄悄换掉 CA。
	verifyCAFingerprints(cas, before, report)

	if opts.DryRun {
		return report, joinErrors(report.failures)
	}
	if len(restart) > 0 {
		restartRenewed(ctx, opts, report, restart)
	}
	appendNoRenewalNote(opts, report)
	return report, joinErrors(report.failures)
}

// newLocalReport 初始化报告并记录续期前的 CA 指纹基线。
func newLocalReport(opts Options, cas []caRef) (*Report, map[string]string) {
	report := &Report{
		Node:           opts.nodeName(),
		CAFingerprints: map[string]string{},
		DryRun:         opts.DryRun,
	}
	// 指纹取自磁盘文件而不是内存里的 CA 对象：后续的“CA 不能变”校验必须能
	// 发现续期期间有人替换了 CA 文件，用内存对象自比永远相等。
	before := map[string]string{}
	for _, ca := range cas {
		before[ca.Name] = fingerprintOfCertFile(ca.CertPath)
		report.CAFingerprints[ca.Name] = before[ca.Name]
	}
	report.Notes = append(report.Notes,
		"CA and ServiceAccount keys are not rotated (CA rotation is not supported in V1): CA fingerprints must match before and after renewal",
		"kubelet client certificates (TLS bootstrap) and kubelet serving certificates are rotated automatically by kubelet and are not handled here",
		"kubeconfigs reference certificate files instead of embedding them, so renewal does not require rewriting kubeconfigs",
	)
	return report, before
}

// selectLeafIDs 解析 --cert 选择；未点名时返回空集合，表示处理全部证书。
func selectLeafIDs(opts Options) (map[pki.CertID]bool, error) {
	selected := map[pki.CertID]bool{}
	for _, name := range opts.CertIDs {
		leaf, ok := pki.DefaultCatalogue.FindLeaf(name)
		if !ok {
			return nil, fmt.Errorf("unknown certificate %q; available: %s", name, certNames())
		}
		selected[leaf.ID] = true
	}
	return selected, nil
}

// pendingRestarts 读取上一次续期留下的待重启组件，先在重启集合里标上它们：
// 即使本次没有证书进入续期窗口，也必须再尝试重启一次。
func pendingRestarts(opts Options, report *Report) (map[string]bool, error) {
	restart := map[string]bool{}
	pending, err := readPending(opts.Paths)
	if err != nil {
		return nil, err
	}
	for _, component := range pending {
		restart[component] = true
	}
	if len(pending) > 0 {
		report.Notes = append(report.Notes, fmt.Sprintf("found component restarts left pending from a previous run: %s (will retry now)", strings.Join(pending, ", ")))
	}
	return restart, nil
}

// renewSelected 逐张处理选中的证书，并把需要重启的组件并入 restart。
func renewSelected(report *Report, opts Options, cas []caRef, selected map[pki.CertID]bool, restart map[string]bool) {
	for _, spec := range pki.DefaultCatalogue.AllLeaves() {
		if len(selected) > 0 && !selected[spec.ID] {
			continue
		}
		for _, component := range report.renewOne(opts, cas, spec, len(selected) > 0) {
			restart[component] = true
		}
	}
}

// verifyCAFingerprints 复核续期期间 CA 文件没有被替换。
func verifyCAFingerprints(cas []caRef, before map[string]string, report *Report) {
	for _, ca := range cas {
		if after := fingerprintOfCertFile(ca.CertPath); after != before[ca.Name] {
			report.failures = append(report.failures,
				fmt.Errorf("CA %s changed during renewal (%s -> %s): this should not happen; investigate immediately",
					ca.Name, before[ca.Name], after))
		}
	}
}

// restartRenewed 重启受影响的组件；重启成功后才清除待重启标记。
func restartRenewed(ctx context.Context, opts Options, report *Report, restart map[string]bool) {
	components := make([]string, 0, len(restart))
	for c := range restart {
		components = append(components, c)
	}
	sort.Strings(components)
	if opts.Restarter == nil {
		message := fmt.Sprintf("no Restarter configured: certificates were renewed, but components were not restarted; restart %s manually", strings.Join(components, ", "))
		opts.Reporter().Warnf("%s", message)
		report.Notes = append(report.Notes, message)
		return
	}
	if err := restartComponents(ctx, opts, components); err != nil {
		report.failures = append(report.failures, err)
		return
	}
	report.Restarted = components
	if err := clearPending(opts.Paths); err != nil {
		report.failures = append(report.failures, fmt.Errorf("failed to clear the certificate pending-restart marker: %w", err))
	}
}

// appendNoRenewalNote 在没有任何续期动作时说明原因。
func appendNoRenewalNote(opts Options, report *Report) {
	if report.Renewed != 0 || report.Failed != 0 {
		return
	}
	if report.caExpiryLimited {
		report.Notes = append(report.Notes, "one or more certificates have reached the CA expiry limit; renewal cannot extend them further—rotate the CA to renew them")
		return
	}
	report.Notes = append(report.Notes, fmt.Sprintf("all certificates are outside the renewal window (%s); nothing to renew", opts.warnBefore()))
}

// renewOne 处理一张叶子证书：存在性、到期窗口、签发者、dry-run、签发与写盘。
// 无论成败都把结果写进 report，返回需要重启的组件列表。
func (r *Report) renewOne(opts Options, cas []caRef, spec pki.Leaf, selected bool) []string {
	now, warnBefore, validity := opts.now(), opts.warnBefore(), opts.validity()
	certPath, keyPath := spec.Paths(opts.Paths)
	certExists := pki.FileExists(certPath)
	keyExists := pki.FileExists(keyPath)
	if !certExists || !keyExists {
		// 未显式选择时跳过：这些证书本来就不属于本机角色。但 `--cert`
		// 明确点名时必须失败——否则会退化成“成功且什么都没做”。
		if !selected {
			return nil
		}
		result := CertificateResult{Name: spec.CertFile, Path: certPath, KeyPath: keyPath}
		if !certExists && !keyExists {
			result.Error = "certificate file is missing on this host"
		} else {
			result.Error = "certificate and private key must exist as a pair (one is missing)"
		}
		r.fail(result, fmt.Errorf("%s: %s", certPath, result.Error))
		return nil
	}

	result := CertificateResult{Name: spec.CertFile, Path: certPath, KeyPath: keyPath}
	leaf, err := pki.LoadCertificate(certPath)
	if err != nil {
		result.Error = err.Error()
		r.fail(result, fmt.Errorf("%s: %w", certPath, err))
		return nil
	}
	result.CommonName = leaf.Subject.CommonName
	result.Issuer = leaf.Issuer.CommonName
	oldNotAfter := leaf.NotAfter
	result.OldNotAfter = &oldNotAfter

	issuer := findIssuer(cas, leaf)
	var issuerCert *x509.Certificate
	if issuer != nil {
		issuerCert = issuer.CA.Cert
	}
	decision := pki.AssessRenewal(leaf, issuerCert, validity, warnBefore, now)
	if !opts.Force && !decision.Needed {
		if !pki.CertificatePairMatches(certPath, keyPath) {
			// 到期窗口的快速路径不能只看证书时间：证书/私钥失配时，旧逻辑
			// 会 skip 并让损坏的成对状态永久保留。继续走到重签，自愈这对凭据。
			result.Warnings = append(result.Warnings, "certificate and private key do not match; renewing")
		} else {
			if decision.CAExpiryLimited {
				result.Skipped = fmt.Sprintf("valid until %s; already at the CA expiry limit (%s): renewal cannot extend it further; rotate the CA to renew this certificate",
					leaf.NotAfter.UTC().Format("2006-01-02"), issuerCert.NotAfter.UTC().Format("2006-01-02"))
				r.caExpiryLimited = true
			} else {
				result.Skipped = fmt.Sprintf("valid until %s; still outside the renewal window (%s)",
					leaf.NotAfter.UTC().Format("2006-01-02"), warnBefore)
			}
			r.Skipped++
			r.Results = append(r.Results, result)
			return nil
		}
	}
	if issuer == nil {
		result.Error = fmt.Sprintf("cannot find the CA that issued this certificate (%s was not issued by a local CA; it may be an enterprise CA)", leaf.Issuer.CommonName)
		r.fail(result, fmt.Errorf("%s: %s", certPath, result.Error))
		return nil
	}
	if opts.DryRun {
		newNotAfter := pki.ClampNotAfter(now.Add(validity), issuer.CA.Cert.NotAfter)
		result.NewNotAfter = &newNotAfter
		result.Renewed = true
		r.Renewed++
		r.Results = append(r.Results, result)
		opts.Reporter().Infof("will renew %s (CA %s, dry-run)", certPath, issuer.Name)
		return nil
	}
	issued, err := issuer.CA.Issue(certConfigFromLeaf(leaf, validity))
	if err != nil {
		result.Error = fmt.Sprintf("renewal failed: %v", err)
		r.fail(result, fmt.Errorf("%s: %v", certPath, err))
		return nil
	}
	// 先写续期待重启标记再落证书：若写盘后、写 marker 前进程崩溃，下次
	// cert renew 会因证书已新而 skip，旧进程永远不会被重启。
	if err := addPending(opts.Paths, spec.Restart); err != nil {
		result.Error = err.Error()
		r.fail(result, fmt.Errorf("%s: failed to record pending-restart state; no new certificate was written: %w", certPath, err))
		return nil
	}
	if err := pki.WriteCertAndKey(certPath, keyPath, issued.Cert, issued.Key); err != nil {
		result.Error = err.Error()
		r.fail(result, err)
		return nil
	}
	result.Renewed = true
	newNotAfter := issued.Cert.NotAfter
	result.NewNotAfter = &newNotAfter
	result.Fingerprint = pki.Fingerprint(issued.Cert)
	result.Warnings = issued.Warnings
	for _, warning := range issued.Warnings {
		// 有效期被钳制到 CA 到期时间：这是终态，下一次运行会按 CA 到期上限
		// 跳过它，只有轮换 CA 才能继续延长。
		warning = fmt.Sprintf("%s: %s", spec.CertFile, warning)
		r.Notes = append(r.Notes, warning)
		opts.Reporter().Warnf("%s", warning)
	}
	r.Renewed++
	r.Results = append(r.Results, result)
	opts.Reporter().Infof("renewed %s (%s -> %s)", certPath,
		leaf.NotAfter.UTC().Format("2006-01-02"), issued.Cert.NotAfter.UTC().Format("2006-01-02"))
	return spec.Restart
}

// restartComponents 重启受影响的组件。
func restartComponents(ctx context.Context, opts Options, components []string) error {
	if opts.Restarter == nil {
		return nil
	}
	if err := opts.Restarter.Restart(ctx, components); err != nil {
		return fmt.Errorf("failed to restart components %s: %w", strings.Join(components, ", "), err)
	}
	opts.Reporter().Infof("restarted affected components: %s", strings.Join(components, ", "))
	return nil
}

// certConfigFromLeaf 保留叶子证书的主题、SAN 与用途。
// 续期是"同一张证书、新的有效期"，不是重新设计 SAN；master 增减带来的 SAN
// 变化由 `certs` phase 处理。
func certConfigFromLeaf(leaf *x509.Certificate, validity time.Duration) pki.CertConfig {
	usages := leaf.ExtKeyUsage
	if len(usages) == 0 {
		usages = pki.UsageServerClient
	}
	return pki.CertConfig{
		CommonName:    leaf.Subject.CommonName,
		Organizations: append([]string(nil), leaf.Subject.Organization...),
		DNSNames:      append([]string(nil), leaf.DNSNames...),
		IPAddresses:   append([]net.IP(nil), leaf.IPAddresses...),
		Usages:        usages,
		Validity:      validity,
	}
}

// findIssuer 返回签发该叶子的 CA，找不到时返回 nil。
func findIssuer(cas []caRef, leaf *x509.Certificate) *caRef {
	for i := range cas {
		if err := leaf.CheckSignatureFrom(cas[i].CA.Cert); err == nil {
			return &cas[i]
		}
	}
	return nil
}

// joinErrors 把多个失败合并成一个错误。
func joinErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		parts := make([]string, 0, len(errs))
		for _, err := range errs {
			parts = append(parts, err.Error())
		}
		return fmt.Errorf("%s", strings.Join(parts, "; "))
	}
}
