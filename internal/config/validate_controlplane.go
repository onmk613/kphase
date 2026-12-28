package config

import (
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/constants"
)

// minPKIDuration 是 caValidity/certValidity 的下限。小于 1h 的有效期没有任何
// 运维意义，却是手滑（写成 8760 没带单位、或把 h 写成 m）的典型表现；kphase
// 的续期窗口按天计，过短的证书在续期之前就会过期。
const minPKIDuration = time.Hour

func validatePKI(res *ValidationResult, c *Cluster, spec *field.Path) {
	p := spec.Child("pki")
	validateEnum(res, p.Child("keyAlgorithm"), c.ControlPlane.PKI.KeyAlgorithm, KeyAlgorithms)
	if c.ControlPlane.PKI.CAValidity.D() < minPKIDuration {
		res.Errors = append(res.Errors, field.Invalid(p.Child("caValidity"), c.ControlPlane.PKI.CAValidity.String(), "must be at least 1h"))
	}
	if c.ControlPlane.PKI.CertValidity.D() < minPKIDuration {
		res.Errors = append(res.Errors, field.Invalid(p.Child("certValidity"), c.ControlPlane.PKI.CertValidity.String(), "must be at least 1h"))
	}
	if c.ControlPlane.PKI.CertValidity.D() > c.ControlPlane.PKI.CAValidity.D() {
		res.Errors = append(res.Errors, field.Invalid(p.Child("certValidity"), c.ControlPlane.PKI.CertValidity.String(), "must not exceed caValidity"))
	}
	for _, ext := range []struct {
		path string
		spec ExternalCASpec
	}{
		{"externalCA", c.ControlPlane.PKI.ExternalCA},
		{"externalFrontProxyCA", c.ControlPlane.PKI.ExternalFrontProxyCA},
		{"externalEtcdCA", c.ControlPlane.PKI.ExternalEtcdCA},
	} {
		if (ext.spec.CertFile == "") != (ext.spec.KeyFile == "") {
			res.Errors = append(res.Errors, field.Invalid(p.Child(ext.path), ext.spec, "certFile and keyFile must be provided together"))
		}
		validateCertFilePath(res, p.Child(ext.path, "certFile"), ext.spec.CertFile, false)
		validateCertFilePath(res, p.Child(ext.path, "keyFile"), ext.spec.KeyFile, false)
	}
}

// validateCertFilePath 校验证书/私钥文件路径：必须是不含空白的绝对路径。
// 相对路径的解析结果取决于组件的工作目录（systemd unit 的 WorkingDirectory），
// 含空白的路径会被 argv 切分拆坏；两者都要到组件启动时才暴露。
func validateCertFilePath(res *ValidationResult, p *field.Path, value string, required bool) {
	if value == "" {
		if required {
			res.Errors = append(res.Errors, field.Required(p, "required for external etcd"))
		}
		return
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		res.Errors = append(res.Errors, field.Invalid(p, value, "must not contain whitespace"))
		return
	}
	if !filepath.IsAbs(value) {
		res.Errors = append(res.Errors, field.Invalid(p, value, "must be an absolute path"))
	}
}

func validateEtcd(res *ValidationResult, c *Cluster, spec *field.Path) {
	p := spec.Child("etcd")
	if !c.ControlPlane.Etcd.IsExternal() {
		validateDataDir(res, p.Child("local", "dataDir"), c.ControlPlane.Etcd.Local.DataDir)
		return
	}
	ext := c.ControlPlane.Etcd.External
	ep := p.Child("external")
	if c.ControlPlane.Etcd.Local.DataDir != "" || len(c.ControlPlane.Etcd.Local.ExtraArgs) > 0 {
		res.warnf("controlPlane.etcd.local is ignored when external etcd is configured")
	}

	if len(ext.Endpoints) == 0 {
		res.Errors = append(res.Errors, field.Required(ep.Child("endpoints"), "required for external etcd"))
	}
	for i, e := range ext.Endpoints {
		if err := validateEtcdEndpoint(e); err != nil {
			res.Errors = append(res.Errors, field.Invalid(ep.Child("endpoints").Index(i), e, err.Error()))
		}
	}
	// 三个文件必填且必须是不含空白的绝对路径：apiserver 原样把它们写进
	// --etcd-cafile/--etcd-certfile/--etcd-keyfile。
	for _, f := range []struct{ name, value string }{
		{"caFile", ext.CAFile}, {"certFile", ext.CertFile}, {"keyFile", ext.KeyFile},
	} {
		validateCertFilePath(res, ep.Child(f.name), f.value, true)
	}
}

func validateControlPlane(res *ValidationResult, c *Cluster, spec *field.Path) {
	p := spec
	validateAPIServer(res, c, p.Child("apiServer"))
	port := c.APIServerPort()
	for i, ep := range c.ControlPlane.ExternalEndpoints {
		ap := p.Child("externalEndpoints").Index(i)
		if _, err := ParseAPIEndpoint(ep, port); err != nil {
			res.Errors = append(res.Errors, field.Invalid(ap, ep, err.Error()))
			continue
		}
		if !strings.Contains(ep, ":") {
			res.warnf("externalEndpoints[%d]=%q has no port; %d is assumed (controlPlane.apiServer.port)", i, ep, port)
		}
		host := EndpointHost(ep)
		masters := c.Cluster.Hosts.Masters()
		for _, m := range masters {
			if m.Address != "" && strings.EqualFold(host, m.Address) {
				if len(masters) == 1 {
					res.warnf("externalEndpoints[%d]=%q is the only master's address, not a VIP/DNS; worker local-proxy is disabled, so adding more masters later will not add API failover until the endpoint is switched to a stable VIP/DNS and nodes are repaired", i, ep)
				} else {
					res.warnf("externalEndpoints[%d]=%q is a master address, not a VIP/DNS; kubelet uses only the first endpoint and will not fail over", i, ep)
				}
				break
			}
		}
	}
	for i, san := range c.ControlPlane.CertSANs {
		if err := validateCertSAN(san); err != nil {
			res.Errors = append(res.Errors, field.Invalid(p.Child("certSANs").Index(i), san, err.Error()))
		}
	}
	warnLocalProxyTopology(res, c)
}

// warnLocalProxyTopology 提示“多 master + 纯 worker + 无 externalEndpoints”的拓扑耦合：
// worker 的 kubelet 会通过 local-proxy 访问全部 master；新增/删除 master 后，已有
// worker 的 haproxy 后端列表不会自动更新，必须显式 repair。生产 HA 通常应使用
// VIP/DNS（externalEndpoints）来消除这个依赖。
func warnLocalProxyTopology(res *ValidationResult, c *Cluster) {
	if len(c.Cluster.Hosts.Masters()) <= 1 || len(c.ControlPlane.ExternalEndpoints) > 0 {
		return
	}
	pureWorkers := 0
	for _, h := range c.Cluster.Hosts {
		if h.IsWorker() && !h.IsMaster() {
			pureWorkers++
		}
	}
	if pureWorkers == 0 {
		return
	}
	res.advisoryf("cluster has %d masters and %d pure workers but no controlPlane.externalEndpoints: "+
		"workers use local-proxy, so adding/removing a master requires running node repair on each worker; "+
		"production HA should configure externalEndpoints (VIP/DNS)", len(c.Cluster.Hosts.Masters()), pureWorkers)
}

// apiServerReservedPorts 是与 kube-apiserver 同机监听的固定端口。
// apiserver 绑定 0.0.0.0，和这些组件同端口时启动就会失败；在 validate
// 阶段拒绝，比安装到一半才发现端口冲突便宜得多。
var apiServerReservedPorts = map[int]string{
	constants.EtcdClientPort:        "etcd client",
	constants.EtcdPeerPort:          "etcd peer",
	constants.EtcdMetricsPort:       "etcd metrics",
	constants.KubeletPort:           "kubelet",
	constants.KubeletHealthzPort:    "kubelet healthz",
	constants.ControllerManagerPort: "kube-controller-manager",
	constants.SchedulerPort:         "kube-scheduler",
	constants.KubeProxyMetricsPort:  "kube-proxy metrics",
	constants.KubeProxyHealthzPort:  "kube-proxy healthz",
	constants.KubeRouterHealthzPort: "kube-router healthz",
	constants.BGPPort:               "kube-router BGP",
	constants.LocalProxyStatsPort:   "worker local-proxy stats",
}

// validateAPIServer 校验 apiserver 端口。
func validateAPIServer(res *ValidationResult, c *Cluster, p *field.Path) {
	port := c.ControlPlane.APIServer.Port
	if port < 1024 || port > 65535 {
		res.Errors = append(res.Errors, field.Invalid(p.Child("port"), port,
			fmt.Sprintf("port %d must be between 1024 and 65535: the worker local-proxy container runs as non-root and cannot bind a privileged port", port)))
		return
	}
	if component, ok := apiServerReservedPorts[port]; ok {
		res.Errors = append(res.Errors, field.Invalid(p.Child("port"), port,
			fmt.Sprintf("port %d is reserved for %s; choose another port", port, component)))
	}
}

var dnsSANPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// validateCertSAN 校验一个证书 SAN：只接受 IPv4 或 DNS 名。
// 拒绝通配符、host:port、路径和空白——这些是手写 SAN 时最常见的错误，
// 而一张含错误 SAN 的 apiserver 证书会在 TLS 握手时才暴露。
func validateCertSAN(raw string) error {
	san := strings.TrimSpace(raw)
	if san == "" {
		return fmt.Errorf("SAN must not be empty")
	}
	if san != raw {
		return fmt.Errorf("SAN must not contain surrounding whitespace")
	}
	if strings.ContainsFunc(san, unicode.IsSpace) || strings.ContainsAny(san, "/:*") {
		return fmt.Errorf("SAN must be an IPv4 address or DNS name (no port, path, wildcard or whitespace)")
	}
	if ip, err := netip.ParseAddr(san); err == nil {
		if ip.Is6() {
			return fmt.Errorf("IPv6 SANs are not supported yet")
		}
		return nil
	}
	if !dnsSANPattern.MatchString(san) {
		return fmt.Errorf("SAN is not a valid DNS name or IPv4 address")
	}
	return nil
}

// validateEtcdEndpoint 校验 external etcd 的 endpoint URL。
// endpoints 会原样进入 apiserver 的 --etcd-servers，所以比 ParseAPIEndpoint
// 更严格的一点是不容忍首尾空白（TrimSpace 不等于原值即拒绝）；其余语义与
// ParseAPIEndpoint 一致：拒绝 userinfo、查询串、fragment 与非法端口。
func validateEtcdEndpoint(raw string) error {
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("must not contain surrounding whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("must be an http(s) URL")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("must contain a host")
	}
	if err := rejectURLExtras(u); err != nil {
		return err
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("must not contain a path")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("invalid port %q", port)
		}
	}
	return nil
}

// validateAudit 校验审计开关、日志参数和内联策略。
func validateAudit(res *ValidationResult, c *Cluster) {
	p := field.NewPath("controlPlane", "audit")
	a := c.ControlPlane.Audit
	if a.LogMaxAge != nil && *a.LogMaxAge < 0 {
		res.Errors = append(res.Errors, field.Invalid(p.Child("logMaxAge"), *a.LogMaxAge, "must be >= 0"))
	}
	if a.LogMaxBackup != nil && *a.LogMaxBackup < 0 {
		res.Errors = append(res.Errors, field.Invalid(p.Child("logMaxBackup"), *a.LogMaxBackup, "must be >= 0"))
	}
	if a.LogMaxSize != nil && *a.LogMaxSize <= 0 {
		res.Errors = append(res.Errors, field.Invalid(p.Child("logMaxSize"), *a.LogMaxSize, "must be > 0"))
	}
	if !a.IsEnabled() {
		if strings.TrimSpace(a.Policy) != "" {
			res.Errors = append(res.Errors, field.Forbidden(p.Child("policy"), "audit policy requires controlPlane.audit.enabled=true"))
		}
		return
	}
	if strings.TrimSpace(a.Policy) == "" {
		return
	}
	var doc struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Rules      []struct {
			Level string `yaml:"level"`
		} `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(a.Policy), &doc); err != nil {
		res.Errors = append(res.Errors, field.Invalid(p.Child("policy"), "invalid YAML", err.Error()))
		return
	}
	if doc.APIVersion != "audit.k8s.io/v1" {
		res.Errors = append(res.Errors, field.Invalid(p.Child("policy", "apiVersion"), doc.APIVersion,
			"must be audit.k8s.io/v1"))
	}
	if doc.Kind != "Policy" {
		res.Errors = append(res.Errors, field.Invalid(p.Child("policy", "kind"), doc.Kind, "must be Policy"))
	}
	if len(doc.Rules) == 0 {
		res.Errors = append(res.Errors, field.Required(p.Child("policy", "rules"), "at least one audit rule is required"))
	}
	for i, rule := range doc.Rules {
		switch rule.Level {
		case "None", "Metadata", "Request", "RequestResponse":
		default:
			res.Errors = append(res.Errors, field.NotSupported(p.Child("policy", "rules").Index(i).Child("level"), rule.Level,
				[]string{"None", "Metadata", "Request", "RequestResponse"}))
		}
	}
}

// validateExtraArgs 检查 extraArgs 的 flag 名格式与保留项。
// extraArgs 是"上游默认值之外的唯一覆盖入口"；但决定集群身份/信任根/数据目录/
// 端口的 flag 由 kphase 管理（见 reserved.go），覆盖它们不会得到合法集群。
// 名字规则与 profile 渲染共用 ValidateExtraArgName，避免“校验放过、渲染失败”。
func validateExtraArgs(res *ValidationResult, c *Cluster) {
	// 组件清单与 render 的取值共用 ExtraArgsSites，新增组件不需要改两处。
	for _, site := range c.ExtraArgsSites() {
		args := site.Args(c)
		for _, k := range slices.Sorted(maps.Keys(args)) {
			v := args[k]
			if err := ValidateExtraArgName(k); err != nil {
				res.Errors = append(res.Errors, field.Invalid(site.Path, k, err.Error()))
				continue
			}
			if reason := ReservedExtraArgReason(site.Component, k); reason != "" {
				res.Errors = append(res.Errors, field.Forbidden(site.Path.Key(k),
					"this flag is managed by kphase and cannot be overridden via extraArgs: "+reason))
			}
			switch {
			case v == "":
				// 渲染只支持 --k=v 形式：空值会被静默丢弃，运维以为 flag 生效了。
				// 布尔 flag 必须显式写 true。
				res.Errors = append(res.Errors, field.Invalid(site.Path.Key(k), v,
					"flag value must not be empty: an empty value is silently dropped; write \"true\" for boolean flags"))
			case strings.ContainsFunc(v, unicode.IsSpace):
				res.Errors = append(res.Errors, field.Invalid(site.Path.Key(k), v,
					"flag value must not contain Unicode whitespace (it would be split into multiple argv elements)"))
			}
		}
	}
	for _, flag := range []string{"audit-log-maxage", "audit-log-maxbackup", "audit-log-maxsize", "audit-policy-file", "audit-log-path"} {
		if _, ok := c.ControlPlane.APIServer.ExtraArgs[flag]; ok {
			res.Errors = append(res.Errors, field.Forbidden(
				field.NewPath("controlPlane", "apiServer", "extraArgs").Key(flag),
				"audit flags are configured under controlPlane.audit"))
		}
	}
}
