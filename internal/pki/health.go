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
func CertificateExists(certPath, keyPath string) bool {
	if !CertificatePairMatches(certPath, keyPath) {
		return false
	}
	certs, err := readCertsFile(certPath)
	if err != nil {
		return false
	}
	return !expiresWithin(certs, constants.DefaultCertWarnBefore, time.Now())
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

// CertificateMatchesConfig 报告已有证书是否按给定的期望身份/SAN/用途签发，
// 它有意忽略有效期时长；调用方需自行结合 CertificateExists 使用。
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
