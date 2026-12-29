package pki

import (
	"crypto/x509"
	"os"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// CertificateExists 判断一份证书/私钥对是否可以继续使用。
// 条件：两个文件都存在、证书可解析、私钥可解析且与证书公钥匹配、
// 证书在 constants.DefaultCertWarnBefore（30 天）的续期阈值之外。
// 任意一项不满足都返回 false，调用方据此重新签发。
//
// 它没有签发 CA 的到期时间，只能套用固定续期窗口。叶子证书尤其可能被
// 钳制到 CA 到期时间，应使用 CertificateNeedsRenewal 判断是否真的需要重签。
func CertificateExists(certPath, keyPath string) bool {
	return !CertificateNeedsRenewal(certPath, keyPath, nil, 0, constants.DefaultCertWarnBefore, time.Now())
}

// CertificatePairMatches 报告证书与私钥是否都存在、可解析且公钥相同。
// 它不检查有效期；certrenew 用它在“证书未进续期窗口”的快速路径上确认
// 证书+私钥仍是一对，避免新证书+旧私钥被误判为健康并跳过。
func CertificatePairMatches(certPath, keyPath string) bool {
	certs, err := readCertsFile(certPath)
	if err != nil {
		return false
	}
	key, err := readKeyFile(keyPath)
	if err != nil {
		return false
	}
	if !publicKeysEqual(certs[0].PublicKey, key.Public()) {
		return false
	}
	return true
}

// CertificateNeedsRenewal 读取磁盘上的证书/私钥对，按签发 CA 与期望 validity
// 判定是否需要重签。文件缺失、不可解析、证书/私钥不匹配都视为需要续期。
// issuer 为 nil 时退化为固定续期窗口，供还没有加载 CA 的调用方使用。
func CertificateNeedsRenewal(certPath, keyPath string, issuer *x509.Certificate, validity, warnBefore time.Duration, now time.Time) bool {
	if !CertificatePairMatches(certPath, keyPath) {
		return true
	}
	certs, err := readCertsFile(certPath)
	if err != nil || len(certs) == 0 {
		return true
	}
	// 叶子证书是第一张；后续链证书仍套用普通到期窗口（签发者上限只约束叶子）。
	if len(certs) > 1 && expiresWithin(certs[1:], warnBefore, now) {
		return true
	}
	return NeedsRenewal(certs[0], issuer, validity, warnBefore, now)
}

// CertificateMatchesConfig 报告已有证书是否按给定的期望身份/SAN/用途签发，
// 它有意忽略有效期时长；调用方需自行结合 NeedsRenewal 或
// CertificateNeedsRenewal 使用。
//
// issuer 非 nil 时还要求证书由该 CA 签发（CheckSignatureFrom），否则返回
// false：CA 被替换（例如 join --replace-pki）之后，旧 CA 签发的叶子证书对
// apiserver 不再有效，必须重签，而不能因为 SAN 一致被当作"有效且一致"跳过。
// issuer 为 nil 表示不校验签发者（调用方还没有加载 CA）。
func CertificateMatchesConfig(certPath string, cfg CertConfig, issuer *x509.Certificate) (bool, error) {
	certs, err := readCertsFile(certPath)
	if err != nil {
		return false, err
	}
	return certMatchesConfig(certs[0], cfg, issuer), nil
}

// certMatchesConfig 把已解析的证书与期望的 CertConfig 比较；issuer 语义见
// CertificateMatchesConfig。
func certMatchesConfig(cert *x509.Certificate, cfg CertConfig, issuer *x509.Certificate) bool {
	if cert == nil {
		return false
	}
	if issuer != nil && cert.CheckSignatureFrom(issuer) != nil {
		return false
	}
	if cert.Subject.CommonName != cfg.CommonName {
		return false
	}
	if !stringsx.SetEqual(cert.Subject.Organization, stringsx.DedupSorted(cfg.Organizations)) {
		return false
	}
	if !stringsx.SetEqual(cert.DNSNames, normalizeDNSNames(cfg.DNSNames)) {
		return false
	}
	ips := make([]string, 0, len(cert.IPAddresses))
	for _, ip := range cert.IPAddresses {
		ips = append(ips, ip.String())
	}
	desiredIPs := make([]string, 0, len(cfg.IPAddresses))
	for _, ip := range normalizeIPs(cfg.IPAddresses) {
		desiredIPs = append(desiredIPs, ip.String())
	}
	if !stringsx.SetEqual(ips, desiredIPs) {
		return false
	}
	usages := cfg.Usages
	if len(usages) == 0 {
		usages = UsageServerClient
	}
	return ekuSetEqual(cert.ExtKeyUsage, usages)
}

func ekuSetEqual(a, b []x509.ExtKeyUsage) bool {
	if len(a) != len(b) {
		return false
	}
	left := make(map[x509.ExtKeyUsage]int, len(a))
	for _, u := range a {
		left[u]++
	}
	for _, u := range b {
		left[u]--
		if left[u] < 0 {
			return false
		}
	}
	return true
}

// FileExists 报告路径存在且是普通文件。
func FileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// earliestExpiry 返回一组证书中最早的 NotAfter。
func earliestExpiry(certs []*x509.Certificate) time.Time {
	earliest := certs[0].NotAfter
	for _, cert := range certs[1:] {
		if cert.NotAfter.Before(earliest) {
			earliest = cert.NotAfter
		}
	}
	return earliest
}

// ExpiresWithin 报告证书是否会在 warnBefore 之内到期（含已过期）。
// 它是续期窗口判定的唯一实现：certrenew 与本包共用，逐字节一致才能对账。
// nil 证书视为"需要续期"：调用方拿到 nil 证书时不应该继续复用它。
func ExpiresWithin(cert *x509.Certificate, warnBefore time.Duration, now time.Time) bool {
	if cert == nil {
		return true
	}
	return notAfterWithin(cert.NotAfter, warnBefore, now)
}

// expiresWithin 报告一组证书（证书链）中最早到期的一张是否已进入续期窗口。
func expiresWithin(certs []*x509.Certificate, warnBefore time.Duration, now time.Time) bool {
	if len(certs) == 0 {
		return true
	}
	return notAfterWithin(earliestExpiry(certs), warnBefore, now)
}

// notAfterWithin 是续期窗口的比较本体：now + warnBefore >= notAfter 即视为
// 到期窗口之内（含已过期）。
func notAfterWithin(notAfter time.Time, warnBefore time.Duration, now time.Time) bool {
	return !now.Add(warnBefore).Before(notAfter)
}

// ClampNotAfter 把期望的叶子证书到期时间钳制到签发 CA 的到期时间：叶子
// 证书不得比 CA 活得更久。issuerNotAfter 为零值时不做钳制。
func ClampNotAfter(notAfter, issuerNotAfter time.Time) time.Time {
	if issuerNotAfter.IsZero() {
		return notAfter
	}
	if notAfter.After(issuerNotAfter) {
		return issuerNotAfter
	}
	return notAfter
}

// RenewalDecision 是 AssessRenewal 的判定结果。
type RenewalDecision struct {
	// Needed 表示证书应当重签：已过期，或进入续期窗口且重签能延长有效期。
	Needed bool
	// CAExpiryLimited 表示证书尚未过期、但已经到达 CA 到期上限：即使重签，
	// NotAfter 也只会钳制到同一时间。这是终态，只能通过轮换 CA 继续延长。
	CAExpiryLimited bool
	// NotAfter 是此刻按期望 validity 重签、并钳制到 issuer 到期时间后的 NotAfter。
	// issuer 为 nil 时只计算 now+validity。
	NotAfter time.Time
}

// AssessRenewal 是叶子证书续期判定的唯一实现：同时考虑续期窗口、期望
// validity 与签发 CA 的到期上限。
//
// 证书在续期窗口内、但重签后的 NotAfter 会被钳制到 CA 到期时间且当前证书
// 已经到达该上限时，返回 Needed=false、CAExpiryLimited=true：重签无法延长
// 有效期，继续尝试只会每天重签并重启组件。调用方应提示操作者轮换 CA。
// issuer 为 nil 时无法计算上限，退化为固定续期窗口。
func AssessRenewal(cert, issuer *x509.Certificate, validity, warnBefore time.Duration, now time.Time) RenewalDecision {
	if validity <= 0 {
		validity = constants.DefaultCertTTL
	}
	decision := RenewalDecision{NotAfter: now.Add(validity)}
	if issuer != nil {
		decision.NotAfter = ClampNotAfter(decision.NotAfter, issuer.NotAfter)
	}
	if cert == nil {
		decision.Needed = true
		return decision
	}
	if !ExpiresWithin(cert, warnBefore, now) {
		return decision
	}
	if !now.Before(cert.NotAfter) {
		decision.Needed = true
		return decision
	}
	if issuer == nil {
		decision.Needed = true
		return decision
	}
	if cert.NotAfter.After(issuer.NotAfter) {
		// 叶子超出 CA 到期上限（不应由本包签发）：重签把它钳回上限。
		decision.Needed = true
		return decision
	}
	if decision.NotAfter.Equal(cert.NotAfter) {
		decision.CAExpiryLimited = true
		return decision
	}
	decision.Needed = decision.NotAfter.After(cert.NotAfter)
	return decision
}

// NeedsRenewal 是 AssessRenewal(...).Needed 的简写，供只需要布尔的调用方使用。
func NeedsRenewal(cert, issuer *x509.Certificate, validity, warnBefore time.Duration, now time.Time) bool {
	return AssessRenewal(cert, issuer, validity, warnBefore, now).Needed
}
