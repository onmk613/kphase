package certs

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/pki"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// PhaseName 是 `certs` phase 的名称。
const PhaseName = "certs"

func init() { phase.MustRegister(&Phase{}) }

// restartMarker 是 certs phase 在 phase 包里的待重启标记名
// （<state>/restart-certs.json）。它记录“证书已重签但组件尚未成功重启”：
// 如果没有它，重启失败或进程在写证书与重启之间被杀后，下一次 certs.Check
// 会因为证书已经匹配新 SAN 而返回 true，永远不重试重启。
const restartMarker = PhaseName

// pendingRestarts 返回尚未成功重启的组件。标记损坏时只告警并清掉它：
// 标记是排障状态而不是安全边界，不能让一个坏文件把 phase 永久卡在“未收敛”。
func pendingRestarts(c *phase.Context) []string {
	components, pending, err := phase.PendingRestart(c, restartMarker)
	switch {
	case err != nil:
		c.Reporter().Warnf("ignoring corrupt certificate pending-restart marker: %v", err)
		_ = phase.ClearRestartMarker(c, restartMarker)
	case pending:
		return components
	}
	return nil
}

// restartFunc 重启因证书重签而受影响的组件。
type restartFunc func(ctx context.Context, c *phase.Context, components map[string]bool) error

// Phase 生成本机 PKI。
type Phase struct{}

// Name 实现 phase.Phase。
func (p *Phase) Name() string { return PhaseName }

// Applies 表示本节点是否持有集群 CA。
// master 和 etcd 节点都需要 CA 私钥；worker 只有 ca.crt（由加入流程下发）。
func (p *Phase) Applies(c *phase.Context) bool {
	return c.Cluster != nil && c.IsMaster()
}

// desiredCert 是一张待签发/校验的叶子证书。
type desiredCert struct {
	leaf pki.Leaf
	cfg  pki.CertConfig
}

// desiredTargets 计算本节点必须具备的每一张证书。
// 纯函数：不读盘、不访问集群，因此可以直接驱动它。
func desiredTargets(c *phase.Context) ([]desiredCert, error) {
	host, ok := c.Self()
	if !ok {
		return nil, fmt.Errorf("cannot resolve this host in the cluster configuration")
	}
	spec := c.Cluster
	validity := spec.CertValidity()
	if validity <= 0 {
		validity = constants.DefaultCertTTL
	}
	// 保留原有校验：非法 keyAlgorithm 即使不参与本 phase 的签发也必须报错。
	if _, err := toKeyAlgorithm(spec.ControlPlane.PKI.KeyAlgorithm); err != nil {
		return nil, err
	}
	target := pki.Target{
		IsMaster: host.IsMaster(),
		IsWorker: host.IsWorker(),
		RunsEtcd: runsEtcd(c),
		KubeVIP:  c.Cluster != nil && c.Cluster.ControlPlane.KubeVIPEnabled(),
	}
	var out []desiredCert
	for _, leaf := range pki.DefaultCatalogue.CertsLeaves(target) {
		cfg := leaf.CertConfig(c.NodeName(), validity)
		switch leaf.ID {
		case pki.CertAPIServer:
			cfg.DNSNames, cfg.IPAddresses = apiServerSANs(c)
		case pki.CertEtcdServer, pki.CertEtcdPeer:
			cfg.DNSNames = []string{c.NodeName(), "localhost"}
			cfg.IPAddresses = ips(append(host.AllAddresses(), "127.0.0.1"))
		}
		out = append(out, desiredCert{leaf: leaf, cfg: cfg})
	}
	return out, nil
}

// apiServerSANs 计算 apiserver 服务端证书的 SAN。
//
// 只断言"本节点真正能服务的名字"：
//   - 公共：kubernetes 的四个 Service 名、Service IP、127.0.0.1、localhost，
//     以及 controlPlane.endpoint、kubeVip.address 与 certSANs；
//   - 本机：Host.Name、NodeName、Host.AllAddresses()。
//
// 不把其它 master 的名字/地址塞进每台证书：证书只应覆盖持有者实际服务的
// 端点，m2 的私钥不该顺带冒充 m1。共享入口请显式写 controlPlane.endpoint/kubeVip.address/certSANs。
// 附带的好处是新增/删除 master 不改变存量 master 的 desired SAN——否则每次
// 扩容都会让所有 master 的 certs phase 判成漂移、重签并重启 apiserver。
func apiServerSANs(c *phase.Context) ([]string, []net.IP) {
	host, _ := c.Self()
	spec := c.Cluster
	apiDNS := []string{
		"kubernetes", "kubernetes.default", "kubernetes.default.svc",
		"kubernetes.default.svc." + spec.Cluster.Network.DNSDomain,
	}
	var apiIPs []string
	if ip, err := clusterconfig.FirstUsableServiceIP(spec.Cluster.Network.ServiceCIDR, 1); err == nil {
		apiIPs = append(apiIPs, ip)
	}
	apiIPs = append(apiIPs, "127.0.0.1")
	if host != nil {
		apiDNS = append(apiDNS, host.Name)
		apiIPs = append(apiIPs, host.AllAddresses()...)
	}
	if nodeName := c.NodeName(); nodeName != "" && (host == nil || nodeName != host.Name) {
		apiDNS = append(apiDNS, nodeName)
	}
	if ep := strings.TrimSpace(spec.ControlPlane.Endpoint); ep != "" {
		dns, ip := splitEndpoint(ep)
		if ip != nil {
			apiIPs = append(apiIPs, ip.String())
		} else {
			apiDNS = append(apiDNS, dns)
		}
	}
	if address, ok := spec.KubeVIPAddress(); ok {
		apiIPs = append(apiIPs, address)
	}
	for _, san := range spec.ControlPlane.CertSANs {
		if ip := net.ParseIP(strings.TrimSpace(san)); ip != nil {
			apiIPs = append(apiIPs, ip.String())
			continue
		}
		apiDNS = append(apiDNS, san)
	}
	apiDNS = append(apiDNS, "localhost")
	return apiDNS, ips(apiIPs)
}

// runsEtcd 表示 etcd 是否运行在本节点。
func runsEtcd(c *phase.Context) bool {
	host, ok := c.Self()
	if !ok {
		return false
	}
	return !c.Cluster.ControlPlane.Etcd.IsExternal() && host.IsMaster()
}

// Check 表示每张证书是否都已存在且可用。
func (p *Phase) Check(_ context.Context, c *phase.Context) (bool, error) {
	// 标记损坏也视为未收敛（HasPendingRestart 的约定）：Run 会清理并覆盖它。
	if phase.HasPendingRestart(c, restartMarker) {
		// 证书可能已经写好，但上次重启失败：必须让 Run 继续完成重启。
		return false, nil
	}
	targets, err := desiredTargets(c)
	if err != nil {
		return false, err
	}
	// CA 先于叶子证书检查：签发者校验需要本机 CA 的证书，而且 CA 缺失时
	// 叶子证书的状态已经没有意义（Run 会 fail closed，不会凭空重建 CA）。
	issuers, done, err := casReady(c)
	if err != nil || !done {
		return false, err
	}
	for _, t := range targets {
		certPath, keyPath := t.leaf.Paths(c.Paths)
		if pki.CertificateNeedsRenewal(certPath, keyPath, issuers[t.leaf.CA], t.cfg.Validity, constants.DefaultCertWarnBefore, time.Now()) {
			return false, nil
		}
		// 读取/解析失败必须上抛而不是当作"未完成"：本地文件损坏不会自愈，
		// 吞掉会让每次 Check 都重签一遍（Run 里会拒绝重签 CA，于是永远卡住）。
		matches, err := pki.CertificateMatchesConfig(certPath, t.cfg, issuers[t.leaf.CA])
		if err != nil {
			return false, fmt.Errorf("certs: failed to check %s: %w", certPath, err)
		}
		if !matches {
			return false, nil
		}
	}
	saKey := c.Paths.ServiceAccountKey()
	saPub := c.Paths.ServiceAccountPub()
	if !pki.FileExists(saKey) || !pki.FileExists(saPub) {
		// 首次 init 由 Run 生成；已安装节点缺失时 Run 会 fail closed。
		return false, nil
	}
	if _, err := pki.LoadServiceAccountKeyPair(saPub, saKey); err != nil {
		return false, fmt.Errorf("ServiceAccount key pair is unusable (%s / %s): %w; "+
			"installed nodes do not automatically recreate the SA key pair; restore it from the certificate bundle or a backup", saPub, saKey, err)
	}
	return true, nil
}

// casReady 报告本机必须持有的每个 CA 是否都已在位且可用，并返回它们的证书
// 供签发者校验使用。
// CA 不套用叶子证书的 30 天续期窗口：否则 CA 临近到期时 Check 会返回 false，
// Run 进而重建 CA、覆盖现有信任根。CA 不可用时与缺失同样返回 (nil, false, nil)，
// 完整原因由 Run 给出（它会拒绝在已安装节点上自动重建 CA）。
func casReady(c *phase.Context) (map[pki.CAID]*x509.Certificate, bool, error) {
	issuers := map[pki.CAID]*x509.Certificate{}
	for _, pair := range caPairs(c) {
		certPath, keyPath := pair.Paths(c.Paths)
		external, externalConfigured, err := externalCA(c, pair.ID)
		if err != nil {
			return nil, false, err
		}
		ca, present, loadErr := pki.LoadCAIfExists(certPath, keyPath)
		if externalConfigured {
			if loadErr != nil {
				return nil, false, loadErr
			}
			if !present || !bytes.Equal(ca.Cert.Raw, external.Cert.Raw) {
				return nil, false, nil
			}
			issuers[pair.ID] = ca.Cert
			continue
		}
		if loadErr != nil || !present || ca == nil {
			return nil, false, nil
		}
		issuers[pair.ID] = ca.Cert
	}
	return issuers, true, nil
}

// Run 创建各个 CA、ServiceAccount 密钥对以及每一张叶子证书。
func (p *Phase) Run(ctx context.Context, c *phase.Context) error {
	return p.run(ctx, c, p.restartComponents)
}

func (p *Phase) run(ctx context.Context, c *phase.Context, restart restartFunc) error {
	report := c.Reporter()

	// 1. CA 与 SA 密钥（幂等：已存在且可用就复用，绝不重签 CA）。
	kas, err := loadCAsForPhase(c, report)
	if err != nil {
		return err
	}
	if err := ensureServiceAccountKeys(c); err != nil {
		return err
	}

	// 2. 叶子证书。
	targets, err := desiredTargets(c)
	if err != nil {
		return err
	}
	reissued := map[string]bool{}
	for _, component := range pendingRestarts(c) {
		reissued[component] = true
	}
	if err := issueLeafCerts(c, report, kas, targets, reissued); err != nil {
		return err
	}
	if err := restart(ctx, c, reissued); err != nil {
		return err
	}
	return clearRestartMarker(c)
}

// loadCAsForPhase 加载或创建本机的全部 CA。
func loadCAsForPhase(c *phase.Context, report output.Reporter) (map[pki.CAID]*pki.CA, error) {
	kas := map[pki.CAID]*pki.CA{}
	for _, pair := range caPairs(c) {
		ca, err := loadOrCreateCA(pair, c.Cluster, c)
		if err != nil {
			return nil, err
		}
		kas[pair.ID] = ca
		certPath, _ := pair.Paths(c.Paths)
		report.Debugf("CA %s ready (%s)", pair.CN(), certPath)
	}
	return kas, nil
}

// ensureServiceAccountKeys 校验或（仅 init 节点）生成 ServiceAccount 密钥对。
func ensureServiceAccountKeys(c *phase.Context) error {
	saKey := c.Paths.ServiceAccountKey()
	saPub := c.Paths.ServiceAccountPub()
	if _, err := pki.LoadServiceAccountKeyPair(saPub, saKey); err != nil {
		keyExists := pki.FileExists(saKey)
		pubExists := pki.FileExists(saPub)
		switch {
		case keyExists || pubExists:
			// 只缺一个或内容不匹配：可能是密钥被替换/损坏。重建会让本机与其他
			// master 的 SA 公钥分叉，已有 token 也无法验证，必须人工恢复。
			return fmt.Errorf("ServiceAccount key pair is unusable (key=%t, pub=%t): %w; "+
				"refusing to recreate it automatically to avoid diverging from other masters; restore it from the certificate bundle or a backup", keyExists, pubExists, err)
		case !c.IsInitNode:
			return fmt.Errorf("ServiceAccount key is missing (key=%t, pub=%t): installed or joined nodes do not generate an SA key automatically; "+
				"confirm the join certificate bundle was imported, or restore from a backup", keyExists, pubExists)
		default:
			if err := pki.GenerateServiceAccountKeyPair(saPub, saKey); err != nil {
				return fmt.Errorf("generate ServiceAccount key pair: %w", err)
			}
		}
	}
	return nil
}

// issueLeafCerts 逐张检查/重签叶子证书，并把受影响组件并入 reissued。
func issueLeafCerts(c *phase.Context, report output.Reporter, kas map[pki.CAID]*pki.CA, targets []desiredCert, reissued map[string]bool) error {
	for _, t := range targets {
		if err := issueLeafCert(c, report, kas, t, reissued); err != nil {
			return err
		}
	}
	return nil
}

// issueLeafCert 在证书缺失、进入续期窗口、SAN/CN/O/EKU 变化或 CA 已被替换时
// 重签一张叶子证书；写证书前先记录待重启组件。
func issueLeafCert(c *phase.Context, report output.Reporter, kas map[pki.CAID]*pki.CA, t desiredCert, reissued map[string]bool) error {
	certPath, keyPath := t.leaf.Paths(c.Paths)
	var issuer *x509.Certificate
	if ca, ok := kas[t.leaf.CA]; ok {
		issuer = ca.Cert
	}
	if !pki.CertificateNeedsRenewal(certPath, keyPath, issuer, t.cfg.Validity, constants.DefaultCertWarnBefore, time.Now()) {
		// 证书“有效”不等于“仍是期望的身份”：SAN/CN/O/EKU 变化、或 CA 被替换
		// （旧 CA 签发的证书）都必须重签，否则新增 externalEndpoint/certSAN 或
		// join --replace-pki 之后 apiserver 会继续出示旧证书。
		matches, matchErr := pki.CertificateMatchesConfig(certPath, t.cfg, issuer)
		if matchErr == nil && matches {
			// CertificateNeedsRenewal 已经判过续期窗口与 CA 到期上限。
			report.Debugf("certificate %s exists, is valid, was issued by the current CA, and matches the expected SANs; skipping", certPath)
			return nil
		}
	}
	ca, ok := kas[t.leaf.CA]
	if !ok {
		return fmt.Errorf("issuing %s requires a CA, but that CA does not exist on this host", t.cfg.CommonName)
	}
	// 在写证书之前落盘 marker：写成功但随后崩溃/重启失败时，下一次
	// Check 仍能发现“证书已换、组件未重启”。
	for _, component := range t.leaf.Restart {
		reissued[component] = true
	}
	if err := writeRestartMarker(c, reissued); err != nil {
		return fmt.Errorf("failed to record pending certificate restarts: %w", err)
	}
	issued, err := ca.Issue(t.cfg)
	if err != nil {
		return fmt.Errorf("issue %s: %w", t.cfg.CommonName, err)
	}
	if err := pki.WriteCertAndKey(certPath, keyPath, issued.Cert, issued.Key); err != nil {
		return err
	}
	for _, warning := range issued.Warnings {
		report.Warnf("%s", warning)
	}
	report.Infof("issued %s", certPath)
	return nil
}

// restartComponents 让已经运行的组件加载新证书。
// 组件 unit 不存在时跳过（首次 init 的 certs phase 早于 control-plane phase）；
// 只有本机确实在运行该组件时才需要重启。
func (p *Phase) restartComponents(ctx context.Context, c *phase.Context, components map[string]bool) error {
	if len(components) == 0 {
		return nil
	}
	names := sortedNames(components)
	var running []string
	for _, name := range names {
		unit := c.Paths.Resolve("/etc/systemd/system/" + name + ".service")
		if !fsutil.FileExists(unit) {
			c.Reporter().Debugf("certificates reissued, but the unit for %s does not exist yet; skipping restart", name)
			continue
		}
		running = append(running, name)
	}
	if len(running) == 0 {
		return clearRestartMarker(c)
	}
	runner, err := controlplane.NewSystemdRunner(controlplane.SystemdRunnerOptions{
		Paths:         c.Paths,
		APIServerPort: c.Cluster.APIServerPort(),
		Report:        func(format string, args ...any) { c.Reporter().Infof(format, args...) },
	})
	if err != nil {
		return fmt.Errorf("failed to create certificate restart executor: %w", err)
	}
	for _, name := range running {
		if err := runner.Restart(ctx, controlplane.Component(name)); err != nil {
			return fmt.Errorf("failed to restart %s after reissuing certificates: %w", name, err)
		}
		c.Reporter().Infof("restarted %s to load the new certificates", name)
	}
	return clearRestartMarker(c)
}

// sortedNames 把组件集合渲染为稳定排序的切片。
func sortedNames(components map[string]bool) []string {
	names := make([]string, 0, len(components))
	for name := range components {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// writeRestartMarker 用 phase 包的通用标记记录待重启组件（幂等合并由调用方
// 通过传入累计集合完成；WriteRestartMarker 会保留最早的 Since）。
func writeRestartMarker(c *phase.Context, components map[string]bool) error {
	return phase.WriteRestartMarker(c, restartMarker, sortedNames(components), "certificates reissued; waiting for components to restart and load the new certificates")
}

// clearRestartMarker 删除待重启标记；不存在时是 no-op。
func clearRestartMarker(c *phase.Context) error {
	return phase.ClearRestartMarker(c, restartMarker)
}

// caPairs 返回本节点必须持有的每个 CA。
func caPairs(c *phase.Context) []pki.Authority {
	var out []pki.Authority
	for _, a := range pki.DefaultCatalogue.Authorities {
		if a.ID == pki.CAEtcd && !runsEtcd(c) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// externalCA 从 controlPlane.pki 的 externalCA / externalFrontProxyCA /
// externalEtcdCA 加载可选的企业 CA；三个信任域各自独立配置。
func externalCA(c *phase.Context, id pki.CAID) (*pki.CA, bool, error) {
	if c == nil || c.Cluster == nil {
		return nil, false, nil
	}
	var ext clusterconfig.ExternalCASpec
	switch id {
	case pki.CAKubernetes:
		ext = c.Cluster.ControlPlane.PKI.ExternalCA
	case pki.CAFrontProxy:
		ext = c.Cluster.ControlPlane.PKI.ExternalFrontProxyCA
	case pki.CAEtcd:
		ext = c.Cluster.ControlPlane.PKI.ExternalEtcdCA
	default:
		return nil, false, nil
	}
	if ext.CertFile == "" && ext.KeyFile == "" {
		return nil, false, nil
	}
	if ext.CertFile == "" || ext.KeyFile == "" {
		return nil, true, fmt.Errorf("%s must provide certFile and keyFile together", externalCAField(id))
	}
	ca, err := pki.LoadCA(ext.CertFile, ext.KeyFile)
	if err != nil {
		return nil, true, fmt.Errorf("failed to load %s (%s / %s): %w", externalCAField(id), ext.CertFile, ext.KeyFile, err)
	}
	return ca, true, nil
}

// externalCAField 返回 CA 对应的配置字段名。
func externalCAField(id pki.CAID) string {
	switch id {
	case pki.CAKubernetes:
		return "controlPlane.pki.externalCA"
	case pki.CAFrontProxy:
		return "controlPlane.pki.externalFrontProxyCA"
	case pki.CAEtcd:
		return "controlPlane.pki.externalEtcdCA"
	default:
		return string(id)
	}
}

// loadOrCreateCA 加载已有的 CA，不存在则新建。
// 关键约束：CA 一旦存在就不允许因为“临近到期/无法解析”被自动重建。CA 轮换
// 会让所有既有叶子证书与 kubeconfig 失效，必须由显式运维流程完成。
func loadOrCreateCA(pair pki.Authority, spec *clusterconfig.Cluster, c *phase.Context) (*pki.CA, error) {
	certPath, keyPath := pair.Paths(c.Paths)
	ca, present, err := pki.LoadCAIfExists(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	external, externalConfigured, err := externalCA(c, pair.ID)
	if err != nil {
		return nil, err
	}
	if externalConfigured {
		if present {
			if !bytes.Equal(ca.Cert.Raw, external.Cert.Raw) {
				return nil, fmt.Errorf("%s does not match the existing cluster CA %s; "+
					"an enterprise CA can only be imported when creating a cluster; an existing CA cannot be overwritten", externalCAField(pair.ID), certPath)
			}
			c.Reporter().Infof("cluster CA matches the enterprise CA; reusing %s", certPath)
			return ca, nil
		}
		if err := external.WriteToDisk(certPath, keyPath); err != nil {
			return nil, fmt.Errorf("failed to import enterprise CA to %s: %w", certPath, err)
		}
		c.Reporter().Infof("imported enterprise CA %s (%s)", external.Cert.Subject.CommonName, certPath)
		return external, nil
	}
	if present {
		return ca, nil
	}
	if !c.IsInitNode {
		// 已安装/正在 join 的节点不应凭空获得新的 CA：这会形成第二套信任根，
		// 既有叶子证书、kubeconfig 与 etcd 数据都可能因此失效。
		return nil, fmt.Errorf("CA %s does not exist on this host (%s and %s): installed or joined nodes do not generate a new CA automatically; "+
			"restore it from the PKI backup, or use kphase init if this is a fresh init", pair.CN(), certPath, keyPath)
	}
	alg, err := toKeyAlgorithm(spec.ControlPlane.PKI.KeyAlgorithm)
	if err != nil {
		return nil, err
	}
	ca, err = pki.NewCA(pair.CN(), alg, spec.CAValidity())
	if err != nil {
		return nil, fmt.Errorf("generate CA %s: %w", pair.CN(), err)
	}
	if err := ca.WriteToDisk(certPath, keyPath); err != nil {
		return nil, err
	}
	c.Reporter().Infof("generated CA %s", pair.CN())
	return ca, nil
}

// toKeyAlgorithm 把配置值映射到 internal/pki。
func toKeyAlgorithm(s string) (pki.KeyAlgorithm, error) {
	switch s {
	case "", clusterconfig.KeyAlgorithmRSA2048:
		return pki.RSA2048, nil
	case clusterconfig.KeyAlgorithmRSA3072:
		return pki.RSA3072, nil
	case clusterconfig.KeyAlgorithmRSA4096:
		return pki.RSA4096, nil
	case clusterconfig.KeyAlgorithmECDSAP256:
		return pki.ECDSAP256, nil
	case clusterconfig.KeyAlgorithmECDSAP384:
		return pki.ECDSAP384, nil
	default:
		return "", fmt.Errorf("unsupported key algorithm %q (options: %s)", s, strings.Join(clusterconfig.KeyAlgorithms, ", "))
	}
}

// splitEndpoint 拆分 "host:port"（也可以是裸主机名），返回主机，并在主机是 IP 时
// 一并返回解析出的地址。
func splitEndpoint(endpoint string) (string, net.IP) {
	e := strings.TrimSpace(strings.TrimSuffix(endpoint, "/"))
	e = strings.TrimPrefix(e, "https://")
	e = strings.TrimPrefix(e, "http://")
	host := e
	if h, _, err := net.SplitHostPort(e); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return "", ip
	}
	return host, nil
}

// ips 解析地址，跳过所有不是 IP 的项。
func ips(addrs []string) []net.IP {
	seen := map[string]bool{}
	var out []net.IP
	for _, a := range addrs {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		// endpoint 可能带端口。
		if host, _, err := net.SplitHostPort(a); err == nil {
			a = host
		}
		ip := net.ParseIP(a)
		if ip == nil || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		out = append(out, ip)
	}
	return out
}
