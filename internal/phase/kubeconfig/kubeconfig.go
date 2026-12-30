package kubeconfig

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/kubeconfig"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/pki"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/stringsx"
)

// PhaseName 是 `kubeconfig` phase 的名称。
const PhaseName = "kubeconfig"

func init() { phase.MustRegister(&Phase{}) }

// Phase 写入本节点的 kubeconfig 文件。
type Phase struct {
}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 报告本节点是否需要 kubeconfig 文件：所有节点都需要。
func (p *Phase) Applies(c *phase.Context) bool {
	_, ok := c.Self()
	return ok
}

// identity 描述 kphase 必须落地的一份凭据。
type identity struct {
	// user 是 kubeconfig 用户条目名，也是证书 CN。
	user string
	// groups 写入证书的 O。
	groups []string
	// conf 是 /etc/kubernetes 内的目标 kubeconfig 文件名。
	conf string
	// certFile/keyFile 是客户端证书路径（位于 PKI 目录内）。
	certFile string
	keyFile  string
	// tokenOnly 标记使用引导令牌而非证书的身份。
	tokenOnly bool
	// server 是该 kubeconfig 指向的 apiserver 地址。
	server func(c *phase.Context) string
}

// serverForBootstrap 返回加入节点做 TLS Bootstrap 时使用的稳定入口。
// worker 直接从 controlPlane.endpoint（kube-vip VIP 或外部 LB/DNS）
// 引导；没有配置入口时回退到第一台 master。写入 kubelet.conf 后
// 的 server 与这里一致，后续只会在入口地址变化时由 kubelet phase 改写。
func serverForBootstrap(c *phase.Context) string {
	return clusterEndpoint(c)
}

// clusterEndpoint 返回 worker 使用的固定 apiserver 端点：controlPlane.endpoint，
// 否则第一台 master 地址。
func clusterEndpoint(c *phase.Context) string {
	if c != nil && c.Cluster != nil {
		port := c.Cluster.APIServerPort()
		if ep, ok := c.Cluster.APIEndpoint(port); ok {
			return ep
		}
	}
	return phase.LocalAPIEndpoint(c)
}

// desiredIdentities 按稳定顺序列出本节点必须拥有的凭据。
func desiredIdentities(c *phase.Context) ([]identity, error) {
	host, ok := c.Self()
	if !ok {
		return nil, fmt.Errorf("cannot resolve this host in the cluster configuration")
	}
	target := pki.Target{
		IsMaster: host.IsMaster(),
		IsWorker: host.IsWorker(),
		KubeVIP:  c.Cluster != nil && c.Cluster.ControlPlane.KubeVIPEnabled(),
	}
	var out []identity
	for _, leaf := range pki.DefaultCatalogue.KubeconfigLeaves(target) {
		user, groups := leaf.SubjectFor(c.NodeName())
		out = append(out, identity{
			user:     user,
			groups:   groups,
			conf:     leaf.KubeconfigFile,
			certFile: leaf.CertFile,
			keyFile:  leaf.KeyFile,
			server:   phase.LocalAPIEndpoint,
		})
	}
	return out, nil
}

// bootstrapIdentity 列出加入中的 worker 基于令牌的 kubeconfig。
func bootstrapIdentity(c *phase.Context) (identity, bool) {
	host, ok := c.Self()
	if !ok || host.IsMaster() {
		return identity{}, false
	}
	return identity{
		user:      constants.UserKubeletBootstrap,
		conf:      constants.BootstrapKubeletKubeconfigName,
		tokenOnly: true,
		// 引导直接使用集群入口（VIP / 外部 LB / 第一台 master）。
		server: serverForBootstrap,
	}, true
}

// Check 报告每个必需的 kubeconfig 是否已存在且携带预期的身份。
// 只判断“文件存在”是不够的：从别的节点拷贝过来的 kubeconfig 会让组件以错误的
// 身份连上 apiserver（例如 worker 拿着 master 的 kubelet 凭据）。因此这里还会
// 解析文件，确认当前上下文的用户名与预期一致。
func (p *Phase) Check(_ context.Context, c *phase.Context) (bool, error) {
	host, ok := c.Self()
	if !ok {
		return false, fmt.Errorf("cannot resolve this host in the cluster configuration")
	}
	if !host.IsMaster() {
		return workerKubeconfigReady(c), nil
	}
	return masterKubeconfigsReady(c)
}

// workerKubeconfigReady 检查 worker 的 kubelet.conf（TLS Bootstrap 后）或
// bootstrap-kubelet.conf（引导阶段）是否满足当前节点的身份要求。
func workerKubeconfigReady(c *phase.Context) bool {
	// worker 完成 TLS Bootstrap 后 kubelet.conf 由 kubelet 自己写入、
	// bootstrap 文件被删除，两者之一属于本节点即视为完成。
	kubeletConf := c.Paths.KubeconfigPath(constants.KubeletKubeconfigName)
	if cred, err := readKubeconfigCredential(kubeletConf); err == nil && cred.user == "system:node:"+c.NodeName() {
		// kubelet.conf 的身份不止 CN：O 与签发 CA 也必须正确，否则这份凭据
		// 会被 apiserver 拒绝。worker 上没有 CA 私钥，只读 CA 证书即可验证
		// 签发者（不需要也不能用 CA 私钥重签）。
		if !workerKubeletCredentialReady(c, cred) {
			return false
		}
		// kubelet.conf 已出现不代表完成：bootstrap 文件里还有明文 join
		// token，必须确认它已被删除；否则清理失败只 Warn 后会永远
		// 被这里当作完成，下次 repair 也不会重试删除。
		bootstrap := c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
		if _, err := os.Lstat(bootstrap); err == nil {
			return false
		}
		return true
	}
	bootstrapConf := c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
	if cred, err := readKubeconfigCredential(bootstrapConf); err == nil &&
		cred.user == constants.UserKubeletBootstrap && cred.server == serverForBootstrap(c) &&
		bootstrapTokenMatches(bootstrapConf, c.JoinSecret) {
		return true
	}
	return false
}

// masterKubeconfigsReady 检查 master 全部客户端 kubeconfig 是否携带预期身份，
// 且指向 kubeconfig phase 管理的证书/私钥对。
func masterKubeconfigsReady(c *phase.Context) (bool, error) {
	// 客户端证书的签发者校验只需要 CA 证书；worker 无 CA 私钥时也走这里。
	issuer, err := pki.LoadCertificate(c.Paths.CertPath(constants.CACertName))
	if err != nil {
		// CA 缺失/不可解析时无法证明任何客户端证书有效；Run 会给出缺失 CA
		// 的明确错误（master 需要私钥签发）。
		return false, nil
	}
	ids, err := desiredIdentities(c)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if !kubeconfigIdentityReady(c, id, issuer) {
			return false, nil
		}
	}
	return userKubeconfigReady(c), nil
}

// kubeconfigIdentityReady 检查一份客户端 kubeconfig 的身份、入口、证书引用与
// 签发者是否都与期望一致。
func kubeconfigIdentityReady(c *phase.Context, id identity, issuer *x509.Certificate) bool {
	expected := id.user
	if id.conf == constants.KubeletKubeconfigName {
		expected = "system:node:" + c.NodeName()
	}
	cred, err := readKubeconfigCredential(c.Paths.KubeconfigPath(id.conf))
	if err != nil || cred.user != expected {
		return false
	}
	if id.server != nil {
		if want := id.server(c); cred.server != want {
			return false
		}
	}
	if cred.credentialErr != nil {
		return false
	}
	// Run 总是把 kubeconfig 指向 kubeconfig phase 管理的那对证书/私钥文件；
	// 指向别处的“同身份副本”不算收敛，否则 certrenew 续期的会是另一对文件。
	certPath := filepath.Clean(c.Paths.CertPath(id.certFile))
	keyPath := filepath.Clean(c.Paths.CertPath(id.keyFile))
	if cred.certFile == "" || cred.keyFile == "" || cred.certFile != certPath || cred.keyFile != keyPath {
		return false
	}
	if !pki.CertificatePairMatches(certPath, keyPath) {
		return false
	}
	return clientCertMatchesCertificate(cred.cert, issuer, id)
}

// isManagedAdminKubeconfig 报告路径是否是 kphase 管理的 admin.conf。
func isManagedAdminKubeconfig(path string) bool {
	return filepath.Base(path) == constants.AdminKubeconfigName &&
		strings.Contains(filepath.ToSlash(path), "/etc/kubernetes/")
}

// userKubeconfigReady 报告 master 的 ~/.kube/config 是否已可用。
// 用户已有自己的 kubeconfig 时视为完成（不会被覆盖）；只有完全缺失时才需要
// Run 创建 admin.conf 的软链。
func userKubeconfigReady(c *phase.Context) bool {
	admin := c.Paths.KubeconfigPath(constants.AdminKubeconfigName)
	if !fsutil.FileExists(admin) {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return true
	}
	link := filepath.Join(home, ".kube", "config")
	if target, err := os.Readlink(link); err == nil {
		return target == admin || !isManagedAdminKubeconfig(target)
	}
	if _, err := os.Lstat(link); err == nil {
		return true
	}
	return false
}

// kubeconfigCredential 是 kubeconfig 当前上下文实际使用的身份与凭据。
type kubeconfigCredential struct {
	// user 是有客户端证书时的证书 CN；只有令牌时回退到 AuthInfo 条目名。
	user string
	// server 是当前上下文的 apiserver 地址。
	server string
	// cert 是读到的客户端证书（令牌凭据为 nil）。
	cert *x509.Certificate
	// certFile/keyFile 是解析后的文件路径；内嵌凭据时为空。
	certFile string
	keyFile  string
	// credentialErr 非 nil 表示证书/私钥这对凭据不可用（缺私钥、不配对等）。
	// 证书 CN 仍会被解析出来，让 Check 能识别这是不是本节点的 kubelet.conf，
	// 而不是把坏凭据误当成“还没 TLS Bootstrap”。
	credentialErr error
}

// resolveKubeconfigPath 把 kubeconfig 里的相对证书路径按 kubeconfig 所在目录解析。
func resolveKubeconfigPath(configPath, value string) string {
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(configPath), value))
}

// readKubeconfigCredential 读取 kubeconfig 当前上下文的用户、server 与客户端凭据，
// 并校验证书/私钥配对。支持引用文件与内嵌 base64 两种形式（TLS Bootstrap 写的
// kubelet.conf 是内嵌证书/私钥）。权限过宽与配置损坏返回错误。
func readKubeconfigCredential(path string) (*kubeconfigCredential, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: permissions %04o are too broad; kubeconfig must be 0600 (readable and writable only by the owner)", path, info.Mode().Perm())
	}
	cfg, err := kubeconfig.Load(path)
	if err != nil {
		return nil, err
	}
	ctx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok || ctx == nil {
		return nil, fmt.Errorf("%s: missing current context", path)
	}
	cluster, ok := cfg.Clusters[ctx.Cluster]
	if !ok || cluster == nil {
		return nil, fmt.Errorf("%s: missing cluster %q", path, ctx.Cluster)
	}
	auth, ok := cfg.AuthInfos[ctx.AuthInfo]
	if !ok || auth == nil {
		return nil, fmt.Errorf("%s: user %q is missing", path, ctx.AuthInfo)
	}
	out := &kubeconfigCredential{server: cluster.Server}
	certPEM := auth.ClientCertificateData
	if len(certPEM) == 0 && auth.ClientCertificate != "" {
		out.certFile = resolveKubeconfigPath(path, auth.ClientCertificate)
		data, err := os.ReadFile(out.certFile)
		if err != nil {
			return nil, fmt.Errorf("%s: failed to read client certificate: %w", path, err)
		}
		certPEM = data
	}
	keyPEM := auth.ClientKeyData
	var keyReadErr error
	if len(keyPEM) == 0 && auth.ClientKey != "" {
		out.keyFile = resolveKubeconfigPath(path, auth.ClientKey)
		data, err := os.ReadFile(out.keyFile)
		if err != nil {
			keyReadErr = fmt.Errorf("%s: failed to read client key: %w", path, err)
		} else {
			keyPEM = data
		}
	}
	if len(certPEM) > 0 {
		// 身份名相同不代表证书身份相同：读实际的客户端证书 CN，不能只相信
		// context.AuthInfo 这个字符串。
		certs, err := pki.ParseCertsPEM(certPEM)
		if err != nil || len(certs) == 0 {
			return nil, fmt.Errorf("%s: cannot parse client certificate: %w", path, err)
		}
		out.cert = certs[0]
		out.user = out.cert.Subject.CommonName
		if keyReadErr != nil {
			out.credentialErr = keyReadErr
			return out, nil
		}
		if len(keyPEM) == 0 {
			out.credentialErr = fmt.Errorf("%s: client certificate has no private key; cannot verify the credential pair", path)
			return out, nil
		}
		if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
			out.credentialErr = fmt.Errorf("%s: client certificate and private key are not a valid pair: %w", path, err)
		}
		return out, nil
	}
	if auth.Token == "" && auth.TokenFile == "" {
		return nil, fmt.Errorf("%s: user %q has no client certificate or token", path, ctx.AuthInfo)
	}
	// 令牌凭据无法离线得到身份名，仍用条目名。
	out.user = ctx.AuthInfo
	return out, nil
}

// bootstrapTokenMatches 报告 bootstrap-kubelet.conf 里的令牌是否就是本次 join
// 携带的令牌。user/server 都对、但令牌属于上一次 join（已过期或已撤销）时，
// Check 不能报告完成——否则 Run 会被跳过，kubelet 永远拿着一个无效令牌引导。
// JoinSecret 为 nil（非 join 流程，例如已安装节点的 sync）时没有"期望的令牌"，
// 不做比较。
func bootstrapTokenMatches(path string, secret *clusterconfig.JoinSecret) bool {
	if secret == nil || secret.Token == "" {
		return true
	}
	cfg, err := kubeconfig.Load(path)
	if err != nil {
		return false
	}
	ctx := cfg.Contexts[cfg.CurrentContext]
	if ctx == nil {
		return false
	}
	auth := cfg.AuthInfos[ctx.AuthInfo]
	return auth != nil && auth.Token == secret.Token
}

// Run 签发客户端证书并写入所有 kubeconfig。
func (p *Phase) Run(_ context.Context, c *phase.Context) error {
	report := c.Reporter()
	ids, err := prepareKubeconfigIdentities(c)
	if err != nil {
		return err
	}
	ca, err := loadPhaseCA(c, ids)
	if err != nil {
		return err
	}
	validity := c.Cluster.CertValidity()
	if validity <= 0 {
		validity = constants.DefaultCertTTL
	}
	for _, id := range ids {
		if err := writeOneKubeconfig(c, id, ca, validity); err != nil {
			return err
		}
	}
	if host, ok := c.Self(); ok && host.IsMaster() {
		if err := installUserKubeconfig(c, report); err != nil {
			return err
		}
	}
	return nil
}

// prepareKubeconfigIdentities 列出需要落地的身份，并处理 worker 的 bootstrap
// 残留：kubelet.conf 已可用时只清理 bootstrap-kubelet.conf，不再追加 token-only
// 身份（node repair 没有 JoinSecret）。
func prepareKubeconfigIdentities(c *phase.Context) ([]identity, error) {
	ids, err := desiredIdentities(c)
	if err != nil {
		return nil, err
	}
	boot, ok := bootstrapIdentity(c)
	if !ok {
		return ids, nil
	}
	if workerKubeletKubeconfigReady(c) {
		if err := clearBootstrapKubeconfig(c); err != nil {
			return nil, err
		}
		return ids, nil
	}
	return append(ids, boot), nil
}

// loadPhaseCA 在需要签发证书时确认 CA 存在并加载（只有 token 引导身份的节点
// 不需要 CA）。
func loadPhaseCA(c *phase.Context, ids []identity) (*pki.CA, error) {
	if !needsCA(ids) {
		return nil, nil
	}
	certPath := c.Paths.CertPath(constants.CACertName)
	if !fsutil.FileExists(certPath) {
		return nil, fmt.Errorf("missing CA certificate %s: run the `certs` phase first (the worker's CA is written during cluster discovery)",
			certPath)
	}
	ca, err := pki.LoadCA(certPath, c.Paths.CertPath(constants.CAKeyName))
	if err != nil {
		return nil, fmt.Errorf("failed to load CA (only a master can issue local credentials): %w", err)
	}
	return ca, nil
}

// writeOneKubeconfig 签发（或复用）一个身份的客户端证书并写出 kubeconfig。
func writeOneKubeconfig(c *phase.Context, id identity, ca *pki.CA, validity time.Duration) error {
	report := c.Reporter()
	confPath := c.Paths.KubeconfigPath(id.conf)
	cfg := kubeconfig.Config{
		User:   id.user,
		Server: id.server(c),
	}
	if id.tokenOnly {
		if c.JoinSecret == nil || c.JoinSecret.Token == "" {
			return fmt.Errorf("generating %s requires a bootstrap token: pass it with --token", id.conf)
		}
		cfg.Token = c.JoinSecret.Token
		cfg.CACertPath = c.Paths.CertPath(constants.CACertName)
	} else {
		certPath := c.Paths.CertPath(id.certFile)
		keyPath := c.Paths.CertPath(id.keyFile)
		created, err := ensureClientCert(c, ca, id, certPath, keyPath, validity)
		if err != nil {
			return err
		}
		if created {
			report.Infof("issued client certificate %s (CN=%s)", certPath, id.user)
		}
		cfg.CACertPath = c.Paths.CertPath(constants.CACertName)
		cfg.ClientCertPath = certPath
		cfg.ClientKeyPath = keyPath
	}
	if err := kubeconfig.WriteToFile(confPath, kubeconfig.Build(cfg)); err != nil {
		return err
	}
	report.Infof("wrote %s", confPath)
	return nil
}

// installUserKubeconfig 在 master 的 ~/.kube/config 建立指向 admin.conf 的软链。
// 这样 master 上直接执行 kubectl 就使用管理员凭据，不需要每次写 --kubeconfig。
// 只创建软链，不覆盖用户已有的 kubeconfig。
func installUserKubeconfig(c *phase.Context, report interface {
	Infof(string, ...any)
	Warnf(string, ...any)
}) error {
	admin := c.Paths.KubeconfigPath(constants.AdminKubeconfigName)
	if !fsutil.FileExists(admin) {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		report.Warnf("cannot determine HOME; skipping the ~/.kube/config symlink (admin.conf is still usable)")
		return nil
	}
	dir := filepath.Join(home, ".kube")
	link := filepath.Join(dir, "config")
	if target, err := os.Readlink(link); err == nil {
		if target == admin {
			return nil
		}
		if !isManagedAdminKubeconfig(target) {
			report.Warnf("%s already exists and points to %s; not overwritten (adjust it manually to use admin.conf)", link, target)
			return nil
		}
		// 已有的 admin.conf 软链：替换为当前集群的 admin.conf。
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("failed to replace %s: %w", link, err)
		}
	}
	if _, err := os.Lstat(link); err == nil {
		report.Warnf("%s already exists; not overwritten (adjust it manually to use admin.conf)", link)
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create %s: %w", dir, err)
	}
	if err := os.Symlink(admin, link); err != nil {
		return fmt.Errorf("failed to create %s: %w", link, err)
	}
	report.Infof("created %s -> %s (kubectl can use it directly)", link, admin)
	return nil
}

// ensureClientCert 创建或复用客户端证书。
// 复用已存在的证书是关键：重复执行 install 不能改变任何 kubeconfig 指向的
// 凭据，否则已经运行的组件会在下一次重启后以另一个身份出现。
// 但复用必须校验“身份 + 签发者”：只按文件存在/未到期复用，会在 CA 被替换或
// 使用另一套集群材料时留下旧 CA 签发的证书，apiserver 直接拒绝。
func ensureClientCert(c *phase.Context, ca *pki.CA, id identity, certPath, keyPath string, validity time.Duration) (bool, error) {
	// 用 CertificatePairMatches 而不是 CertificateExists：后者把 30 天续期窗口
	// 也算作“不可复用”。KubeconfigLeaves 不在 certs phase 的 CertsLeaves 里，
	// 进入续期窗口后的重签与组件重启是 certrenew 的职责（它会登记 pending
	// restart）；kubeconfig phase 若也在窗口内重签，会绕开 certrenew 的重启标记。
	// Check 必须与这里保持同一判定：CN、O、issuer 与证书/私钥配对，不看到期窗口。
	if pki.CertificatePairMatches(certPath, keyPath) && clientCertMatches(certPath, ca.Cert, id) {
		return false, nil
	}
	issued, err := ca.Issue(pki.CertConfig{
		CommonName:    id.user,
		Organizations: id.groups,
		Usages:        pki.UsageClient,
		Validity:      validity,
	})
	if err != nil {
		return false, fmt.Errorf("failed to issue client certificate for %s: %w", id.user, err)
	}
	if err := pki.WriteCertAndKey(certPath, keyPath, issued.Cert, issued.Key); err != nil {
		return false, err
	}
	for _, warning := range issued.Warnings {
		c.Reporter().Warnf("%s", warning)
	}
	return true, nil
}

// clientCertMatches 报告现有证书是否具有预期身份，并由当前 CA 签发。
func clientCertMatches(certPath string, issuer *x509.Certificate, id identity) bool {
	cert, err := pki.LoadCertificate(certPath)
	if err != nil {
		return false
	}
	return clientCertMatchesCertificate(cert, issuer, id)
}

// clientCertMatchesCertificate 是 kubeconfig phase 检查客户端证书的唯一判定：
// CN、O 组与签发者都必须匹配。证书/私钥配对由调用方用 CertificatePairMatches
// 或 tls.X509KeyPair 校验（内嵌凭据没有文件路径）。
func clientCertMatchesCertificate(cert, issuer *x509.Certificate, id identity) bool {
	if cert == nil || issuer == nil {
		return false
	}
	if cert.Subject.CommonName != id.user {
		return false
	}
	if !stringsx.SetEqual(cert.Subject.Organization, id.groups) {
		return false
	}
	return cert.CheckSignatureFrom(issuer) == nil
}

// workerKubeletKubeconfigReady 报告 worker 的 kubelet.conf 是否已经完成 TLS
// Bootstrap：证书 CN/O 正确、由当前集群 CA 签发、证书与私钥配对。它只读 CA
// 证书而不需要 CA 私钥，因此 worker（无 CA 私钥）也能完成这个判定。
// 不检查到期窗口：kubelet 会通过 TLS Bootstrap 自动轮换自己的客户端证书。
func workerKubeletKubeconfigReady(c *phase.Context) bool {
	cfg, err := readKubeconfigCredential(c.Paths.KubeconfigPath(constants.KubeletKubeconfigName))
	if err != nil {
		return false
	}
	return workerKubeletCredentialReady(c, cfg)
}

// workerKubeletCredentialReady 对已解析的 kubelet.conf 凭据做完整身份校验。
func workerKubeletCredentialReady(c *phase.Context, cred *kubeconfigCredential) bool {
	if cred == nil || cred.credentialErr != nil || cred.cert == nil {
		return false
	}
	if cred.user != "system:node:"+c.NodeName() {
		return false
	}
	issuer, err := pki.LoadCertificate(c.Paths.CertPath(constants.CACertName))
	if err != nil {
		return false
	}
	return clientCertMatchesCertificate(cred.cert, issuer, identity{
		user:   cred.user,
		groups: []string{constants.GroupSystemNodes},
	})
}

// clearBootstrapKubeconfig 删除 TLS Bootstrap 完成后残留的引导 kubeconfig。
// 文件不存在是幂等的；删除失败必须返回错误（否则 Check 会一直 false，
// 但只有下一次 repair 才重试）。
func clearBootstrapKubeconfig(c *phase.Context) error {
	path := c.Paths.KubeconfigPath(constants.BootstrapKubeletKubeconfigName)
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to remove leftover %s: %w", path, err)
	}
	c.Reporter().Infof("removed %s (TLS Bootstrap is complete; prevents a leftover join token)", path)
	return nil
}

// needsCA 报告是否有任何身份需要客户端证书。
func needsCA(ids []identity) bool {
	for _, id := range ids {
		if !id.tokenOnly {
			return true
		}
	}
	return false
}
