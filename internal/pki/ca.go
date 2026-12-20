package pki

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// clockSkew 是签发证书时向前回溯的时钟偏移，避免刚签发的证书被
// 时钟略快的节点判为「尚未生效」。
const clockSkew = 5 * time.Minute

// 证书用途预设。未显式指定时使用 UsageServerClient，覆盖多数控制面证书的握手需求。
var (
	// UsageServer 是服务端证书用途。
	UsageServer = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	// UsageClient 是客户端证书用途。
	UsageClient = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	// UsageServerClient 同时具备服务端与客户端用途。
	UsageServerClient = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
)

// CertConfig 描述一张待签发叶子证书。
// 零值下：PublicKey 为空表示由 Sign 现场生成新私钥；Validity 为空取
// constants.DefaultCertTTL；Usages 为空取 UsageServerClient。
type CertConfig struct {
	// CommonName 是证书 CN，必填。
	CommonName string
	// Organizations 是证书 O，对应 k8s 的 group（如 kphase:cluster-admins）。
	Organizations []string
	// DNSNames 和 IPAddresses 是 SAN；渲染前会去重排序。
	DNSNames    []string
	IPAddresses []net.IP
	// Usages 是扩展密钥用途。
	Usages []x509.ExtKeyUsage
	// Validity 是有效期，从签发时刻算起。
	Validity time.Duration
	// PublicKey 非空时用它签证书（调用方自己保管私钥，此时 Sign 返回的
	// crypto.Signer 为 nil）；为空时由 Sign 生成新私钥并返回。
	PublicKey crypto.PublicKey
}

// normalizeDNSNames 去重（大小写不敏感，保留首次出现的写法）并排序。
func normalizeDNSNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i]), strings.ToLower(out[j])
		if li == lj {
			return out[i] < out[j]
		}
		return li < lj
	})
	return out
}

// normalizeIPs 归一化（IPv4 收敛成 4 字节）、去重并排序。
func normalizeIPs(ips []net.IP) []net.IP {
	seen := make(map[string]net.IP, len(ips))
	for _, ip := range ips {
		if ip == nil {
			continue
		}
		norm := ip.To4()
		if norm == nil {
			norm = ip.To16()
		}
		if norm == nil {
			continue
		}
		seen[norm.String()] = norm
	}
	out := make([]net.IP, 0, len(seen))
	for _, ip := range seen {
		out = append(out, ip)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// CA 是自签的证书颁发机构。
type CA struct {
	// Cert 是 CA 证书，IsCA 为 true。
	Cert *x509.Certificate
	// Key 是 CA 私钥；不要在错误信息或日志中输出它。
	Key crypto.Signer
	// Chain 是证书链：Chain[0] 是签发 CA，后续是中间/根证书（可选）。
	Chain []*x509.Certificate
}

// NewCA 生成一个自签 CA。alg 为空时用默认算法，validity 为空时取
// constants.DefaultCATTL（10 年）。
func NewCA(cn string, alg KeyAlgorithm, validity time.Duration) (*CA, error) {
	if strings.TrimSpace(cn) == "" {
		return nil, errEmptyCommonName()
	}
	if alg == "" {
		alg = DefaultKeyAlgorithm
	}
	if !alg.Valid() {
		return nil, errUnsupportedAlgorithm(string(alg))
	}
	if validity <= 0 {
		validity = constants.DefaultCATTL
	}
	key, err := alg.NewPrivateKey()
	if err != nil {
		return nil, err
	}
	serial, err := newSerialNumber()
	if err != nil {
		return nil, err
	}
	now := time.Now().Truncate(time.Second)
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, errSignFailed(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errSignFailed(err)
	}
	return &CA{Cert: cert, Key: key, Chain: []*x509.Certificate{cert}}, nil
}

// LoadCA 从磁盘读取 CA 证书与私钥，并校验：私钥与证书公钥匹配、证书是 CA。
// certPath 可以包含证书链：第一张是签发 CA，后续是中间/根证书；整条链保存在
// CA.Chain 中，WriteToDisk 会原样写回。
// CA 已过期时返回错误：继续用它签发的叶子证书会被组件拒绝。
func LoadCA(certPath, keyPath string) (*CA, error) {
	certs, err := readCertsFile(certPath)
	if err != nil {
		return nil, err
	}
	key, err := readKeyFile(keyPath)
	if err != nil {
		return nil, err
	}
	return newCAFromParts(certs, key)
}

// LoadCAIfExists 加载已有 CA，**不应用叶子证书的续期窗口**（叶子证书的 30 天
// 阈值不适用于 CA）。
// 返回值语义：
// - 两个文件都不存在：(nil, false, nil)，调用方可以生成新 CA；
// - 只存在一个，或内容不可用/已过期：(nil, true, err)，调用方必须报错，
// **绝不能**因此重建 CA——那会让既有证书与信任链全部失效；
// - 可用：(ca, true, nil)。
func LoadCAIfExists(certPath, keyPath string) (*CA, bool, error) {
	certExists := FileExists(certPath)
	keyExists := FileExists(keyPath)
	if !certExists && !keyExists {
		return nil, false, nil
	}
	if !certExists || !keyExists {
		return nil, true, fmt.Errorf(
			"incomplete CA material: %s exists=%t, %s exists=%t; kphase will not rebuild the CA automatically to avoid breaking the existing trust chain",
			certPath, certExists, keyPath, keyExists)
	}
	ca, err := LoadCA(certPath, keyPath)
	if err != nil {
		return nil, true, fmt.Errorf("existing CA is unusable (refusing to rebuild automatically to avoid breaking the cluster trust chain): %w", err)
	}
	return ca, true, nil
}

// LoadCertificate 从 PEM 文件读取第一张证书。
// 用于复用既有叶子证书前的身份/签发者校验；只返回第一张证书。
func LoadCertificate(path string) (*x509.Certificate, error) {
	certs, err := readCertsFile(path)
	if err != nil {
		return nil, err
	}
	return certs[0], nil
}

func newCAFromParts(certs []*x509.Certificate, key crypto.Signer) (*CA, error) {
	if len(certs) == 0 || certs[0] == nil {
		return nil, errNoCertificate
	}
	cert := certs[0]
	if key == nil {
		return nil, errNoPrivateKey
	}
	if !cert.IsCA {
		return nil, notCAError(cert.Subject.CommonName)
	}
	if !publicKeysEqual(cert.PublicKey, key.Public()) {
		return nil, keyMismatchError(cert.Subject.CommonName)
	}
	if !time.Now().Before(cert.NotAfter) {
		return nil, errCAExpired(cert.Subject.CommonName, cert.NotAfter)
	}
	return &CA{Cert: cert, Key: key, Chain: certs}, nil
}

// WriteToDisk 原子地把 CA 证书（0644）与私钥（0600）写入磁盘。
// 证书文件包含整条链（Chain 为空时只有 CA 自身），供 apiserver/etcd 原样加载；
// 与 WriteCertAndKey 的唯一差异就是这里写出的是链式 PEM。
// 两个文件作为一个单元提交：任何一个写失败都不会留下"新证书 + 旧私钥"的半对。
func (ca *CA) WriteToDisk(certPath, keyPath string) error {
	if ca == nil {
		return errNoCA
	}
	if ca.Cert == nil {
		return errNoCertificate
	}
	if ca.Key == nil {
		return errNoPrivateKey
	}
	chain := ca.Chain
	if len(chain) == 0 {
		chain = []*x509.Certificate{ca.Cert}
	}
	for _, cert := range chain {
		if cert == nil || len(cert.Raw) == 0 {
			return errNoCertificate
		}
	}
	return writeCertsAndKey(certPath, keyPath, chain, ca.Key)
}

// Issued 是一次签发的产物。
type Issued struct {
	// Cert 是签出的叶子证书。
	Cert *x509.Certificate
	// Key 是新生成的私钥；cfg.PublicKey 非空时为 nil（私钥由调用方保管）。
	Key crypto.Signer
	// Warnings 非空表示签发成功但与请求不完全一致（目前只有"有效期被钳制到
	// CA 到期时间"一种）。调用方应把它呈现给操作者，而不是静默丢弃。
	Warnings []string
}

// Issue 用 CA 签发一张叶子证书，并返回附带告警的结果。
// cfg.PublicKey 为空时现场生成新私钥并放进 Key；
// cfg.PublicKey 非空时 Key 为 nil（私钥由调用方保管）。
// 除 CA 校验外，本函数不接受任何外部提供的 x509 模板，因此不可能签出 CA 证书。
//
// 有效期超过 CA 到期时间时不报错：NotAfter 被钳制到 ca.Cert.NotAfter，并在
// Warnings 里告知。CA 本身已过期时仍然返回硬错误——签出一张出生即过期的
// 证书没有意义，而且说明 CA 轮换已经被拖延到必须人工处理。
func (ca *CA) Issue(cfg CertConfig) (*Issued, error) {
	if ca == nil || ca.Cert == nil || ca.Key == nil {
		return nil, errNoCA
	}
	var (
		signer crypto.Signer
		pub    = cfg.PublicKey
	)
	if pub == nil {
		alg, err := ca.leafKeyAlgorithm()
		if err != nil {
			return nil, err
		}
		key, err := alg.NewPrivateKey()
		if err != nil {
			return nil, err
		}
		signer, pub = key, key.Public()
	}
	cert, warnings, err := ca.issue(cfg, pub)
	if err != nil {
		return nil, err
	}
	return &Issued{Cert: cert, Key: signer, Warnings: warnings}, nil
}

// issue 组装模板并签名，返回证书与告警。CSR 的 extension 一律不复制，只取其公钥。
func (ca *CA) issue(cfg CertConfig, pub crypto.PublicKey) (*x509.Certificate, []string, error) {
	if strings.TrimSpace(cfg.CommonName) == "" {
		return nil, nil, errEmptyCommonName()
	}
	if pub == nil {
		return nil, nil, errNoPublicKey
	}
	validity := cfg.Validity
	if validity <= 0 {
		validity = constants.DefaultCertTTL
	}
	usages := cfg.Usages
	if len(usages) == 0 {
		usages = UsageServerClient
	}
	serial, err := newSerialNumber()
	if err != nil {
		return nil, nil, err
	}
	keyUsage := x509.KeyUsageDigitalSignature
	if _, ok := pub.(*rsa.PublicKey); ok {
		keyUsage |= x509.KeyUsageKeyEncipherment
	}
	now := time.Now().Truncate(time.Second)
	if !now.Before(ca.Cert.NotAfter) {
		return nil, nil, errCAExpired(ca.Cert.Subject.CommonName, ca.Cert.NotAfter)
	}
	// 叶子证书的有效期不得超过 CA：否则 CA 到期后叶子证书仍然"看起来有效"，
	// 组件会在 CA 过期后突然全部拒绝。以前这里直接报错，现在改为钳制并告知——
	// 报错只会让 certs phase / cert renew 在 CA 临近到期时整体失败，操作者反而
	// 失去了把叶子证书续到 CA 最后一刻的机会。
	requested := now.Add(validity)
	notAfter := requested
	var warnings []string
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter
		warnings = append(warnings, fmt.Sprintf(
			"certificate %s was requested to be valid until %s, beyond CA %s expiry time %s: validity was clamped to the CA expiry; schedule CA rotation soon",
			cfg.CommonName, requested.UTC().Format(time.RFC3339), ca.Cert.Subject.CommonName, ca.Cert.NotAfter.UTC().Format(time.RFC3339)))
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cfg.CommonName, Organization: stringsx.DedupSorted(cfg.Organizations)},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              notAfter,
		KeyUsage:              keyUsage,
		ExtKeyUsage:           append([]x509.ExtKeyUsage(nil), usages...),
		DNSNames:              normalizeDNSNames(cfg.DNSNames),
		IPAddresses:           normalizeIPs(cfg.IPAddresses),
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.Cert, pub, ca.Key)
	if err != nil {
		return nil, nil, errSignFailed(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, errSignFailed(err)
	}
	return cert, warnings, nil
}

// leafKeyAlgorithm 返回 CA 私钥对应的算法，用于给新叶子生成同族密钥。
func (ca *CA) leafKeyAlgorithm() (KeyAlgorithm, error) {
	alg, err := keyAlgorithmOf(ca.Key)
	if err != nil {
		return "", fmt.Errorf("cannot determine CA key algorithm: %w", err)
	}
	return alg, nil
}

// newSerialNumber 生成 128 位随机序列号。
func newSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, errSerialFailed(err)
	}
	if serial.Sign() == 0 {
		serial = big.NewInt(1)
	}
	return serial, nil
}
