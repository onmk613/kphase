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

	"github.com/onmk613/kphase/internal/constants"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
		validateVersionOverride(res, p.Child("local", "version"), c.ControlPlane.Etcd.Local.Version)
		validateDataDir(res, p.Child("local", "dataDir"), c.ControlPlane.Etcd.Local.DataDir)
		return
	}
	ext := c.ControlPlane.Etcd.External
	ep := p.Child("external")
	if c.ControlPlane.Etcd.Local.Version != "" || c.ControlPlane.Etcd.Local.DataDir != "" || len(c.ControlPlane.Etcd.Local.ExtraArgs) > 0 {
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
	endpoint := strings.TrimSpace(c.ControlPlane.Endpoint)
	endpointPath := p.Child("endpoint")
	endpointValid := false
	if endpoint != "" {
		if _, err := ParseAPIEndpoint(endpoint); err != nil {
			res.Errors = append(res.Errors, field.Invalid(endpointPath, endpoint, err.Error()))
		} else {
			endpointValid = true
			if h, ok := hostWithAddress(c, EndpointHost(endpoint)); ok && h.IsMaster() {
				if len(c.Cluster.Hosts.Masters()) == 1 {
					res.warnf("controlPlane.endpoint=%q is the only master's address, not a VIP/DNS; adding more masters later will not add API failover until the endpoint is switched to a stable VIP/DNS and nodes are repaired", endpoint)
				} else {
					res.warnf("controlPlane.endpoint=%q is a master address, not a VIP/DNS; kubelet will not fail over", endpoint)
				}
			}
		}
	}
	for i, san := range c.ControlPlane.CertSANs {
		if err := validateCertSAN(san); err != nil {
			res.Errors = append(res.Errors, field.Invalid(p.Child("certSANs").Index(i), san, err.Error()))
		}
	}
	validateKubeVIP(res, c, p, endpoint, endpointValid)
	// 纯 worker 必须通过集群 API 入口访问 apiserver；多 master 且存在任何
	// worker 角色（含混合节点）时，DaemonSet 的 kubeconfig 也需要稳定入口，
	// 否则会全部退化到第一台 master。启用 kube-vip 时入口必填，由 validateKubeVIP 报错。
	if endpoint == "" && needsStableAPIEndpoint(c) && !c.ControlPlane.KubeVIPEnabled() {
		res.Errors = append(res.Errors, field.Required(endpointPath,
			"workers need a stable API endpoint: set controlPlane.endpoint to the kubelet-facing URL (https://host:port), for example a DNS name pointing to the external LB or VIP"))
	}
}

// needsStableAPIEndpoint 报告该拓扑是否必须显式配置稳定 API 入口：
// 纯 worker 需要访问远端 apiserver；多 master 且存在 worker 角色时，
// DaemonSet（kube-proxy/kube-router）也依赖该入口，不能只回退到第一台 master。
func needsStableAPIEndpoint(c *Cluster) bool {
	if c == nil {
		return false
	}
	if c.HasPureWorkers() {
		return true
	}
	return len(c.Cluster.Hosts.Masters()) > 1 && len(c.Cluster.Hosts.Workers()) > 0
}

// hostWithAddress 返回声明了给定地址（address 或 matchAddresses）的节点。
func hostWithAddress(c *Cluster, address string) (Host, bool) {
	if c == nil || address == "" {
		return Host{}, false
	}
	for _, h := range c.Cluster.Hosts {
		for _, addr := range h.AllAddresses() {
			if strings.EqualFold(address, addr) {
				return h, true
			}
		}
	}
	return Host{}, false
}

// validateKubeVIP 校验收到的 kube-vip 配置。默认使用 ARP + leader election、
// 单个 IPv4 VIP、与 apiserver 同端口；这些限制在 validate 阶段就拒绝，避免
// 安装到一半才由 kube-vip 报错。
func validateKubeVIP(res *ValidationResult, c *Cluster, p *field.Path, endpoint string, endpointValid bool) {
	v := c.ControlPlane.KubeVIP
	if v == nil {
		return
	}
	vipPath := p.Child("kubeVip")
	validateVersionOverride(res, vipPath.Child("version"), v.Version)
	if !v.Enabled {
		if v.Version != "" || v.Address != "" || v.Interface != "" || v.HealthCheck != nil || len(v.ExtraArgs) > 0 {
			res.warnf("controlPlane.kubeVip settings are ignored when controlPlane.kubeVip.enabled is false")
		}
		return
	}
	validateVIPInterface(res, vipPath.Child("interface"), v.Interface)

	addressPath := vipPath.Child("address")
	switch {
	case v.Address == "":
		res.Errors = append(res.Errors, field.Required(addressPath,
			"kubeVip.address is required when controlPlane.kubeVip.enabled=true"))
	default:
		addr, err := netip.ParseAddr(v.Address)
		switch {
		case err != nil || !addr.Is4():
			res.Errors = append(res.Errors, field.Invalid(addressPath, v.Address, "kubeVip.address must be an IPv4 literal"))
		case !addr.IsGlobalUnicast():
			res.Errors = append(res.Errors, field.Invalid(addressPath, v.Address, "VIP must be a usable unicast IPv4 address"))
		default:
			if h, ok := hostWithAddress(c, v.Address); ok {
				res.Errors = append(res.Errors, field.Invalid(addressPath, v.Address,
					fmt.Sprintf("VIP must not be the address of host %s; reserve a separate VIP", h.Name)))
			}
			for _, cidr := range []struct{ field, value string }{
				{"cluster.network.podCIDR", c.Cluster.Network.PodCIDR},
				{"cluster.network.serviceCIDR", c.Cluster.Network.ServiceCIDR},
			} {
				prefix, err := netip.ParsePrefix(strings.TrimSpace(cidr.value))
				if err == nil && prefix.Contains(addr) {
					res.Errors = append(res.Errors, field.Invalid(addressPath, v.Address,
						fmt.Sprintf("VIP must not overlap %s (%s); reserve an address outside the cluster CIDRs", cidr.field, cidr.value)))
				}
			}
		}
	}

	endpointPath := p.Child("endpoint")
	switch {
	case endpoint == "":
		res.Errors = append(res.Errors, field.Required(endpointPath,
			"kube-vip requires controlPlane.endpoint (https://<host>:<port>, for example a DNS name resolving to the VIP)"))
	case endpointValid:
		ep := strings.TrimSpace(endpoint)
		if port, ok := explicitEndpointPort(ep); ok && port != c.APIServerPort() {
			res.Errors = append(res.Errors, field.Invalid(endpointPath, ep,
				fmt.Sprintf("kube-vip VIP port %d must equal controlPlane.apiServer.port %d", port, c.APIServerPort())))
		}
	}

	if len(c.Cluster.Hosts.Masters()) == 1 {
		res.warnf("kube-vip is enabled on a single-master cluster: the VIP has no control-plane failover target")
	}
	if v.HealthCheck != nil {
		hc := v.HealthCheck
		if hc.PeriodSeconds < 0 {
			res.Errors = append(res.Errors, field.Invalid(vipPath.Child("healthCheck", "periodSeconds"), hc.PeriodSeconds, "must be positive"))
		}
		if hc.TimeoutSeconds < 0 {
			res.Errors = append(res.Errors, field.Invalid(vipPath.Child("healthCheck", "timeoutSeconds"), hc.TimeoutSeconds, "must be positive"))
		}
		if hc.FailureThreshold < 0 {
			res.Errors = append(res.Errors, field.Invalid(vipPath.Child("healthCheck", "failureThreshold"), hc.FailureThreshold, "must be positive"))
		}
	}
}

func validateVIPInterface(res *ValidationResult, p *field.Path, value string) {
	if value == "" || value == KubeVIPInterfaceAuto {
		return
	}
	if len(value) > 15 || strings.ContainsAny(value, "/ \t\r\n") || value == "." || value == ".." {
		res.Errors = append(res.Errors, field.Invalid(p, value, "must be 'auto' or a Linux interface name (at most 15 bytes, no whitespace or '/')"))
	}
}

// explicitEndpointPort 返回 endpoint 中显式写出的端口；没有端口时 ok=false。
// 调用前 endpoint 已经过 ParseAPIEndpoint 校验。
func explicitEndpointPort(endpoint string) (port int, ok bool) {
	raw := strings.TrimSpace(endpoint)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Port() == "" {
		return 0, false
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil {
		return 0, false
	}
	return n, true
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
}

// validateAPIServer 校验 apiserver 端口。
func validateAPIServer(res *ValidationResult, c *Cluster, p *field.Path) {
	port := c.ControlPlane.APIServer.Port
	if port < 1024 || port > 65535 {
		res.Errors = append(res.Errors, field.Invalid(p.Child("port"), port,
			fmt.Sprintf("port %d must be between 1024 and 65535", port)))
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

// validateAudit 校验审计开关、日志参数、内联策略与策略文件路径。
// policyFile 的文件内容不在普通配置校验中读取：它会由 master 的渲染/摘要路径
// 通过 AuditSpec.EffectivePolicy 延迟加载，见 internal/config/auditpolicy.go。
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
	policySet := strings.TrimSpace(a.Policy) != ""
	// policyFile 按原值判断是否设置：全空白路径也要报错，不能当作"未设置"
	// 而静默回退到内置策略。
	policyFileSet := a.PolicyFile != ""
	if !a.IsEnabled() {
		if policySet {
			res.Errors = append(res.Errors, field.Forbidden(p.Child("policy"), "audit policy requires controlPlane.audit.enabled=true"))
		}
		if policyFileSet {
			res.Errors = append(res.Errors, field.Forbidden(p.Child("policyFile"), "audit policy requires controlPlane.audit.enabled=true"))
		}
		return
	}
	if policySet && policyFileSet {
		res.Errors = append(res.Errors, field.Invalid(p.Child("policyFile"), a.PolicyFile,
			"policy and policyFile are mutually exclusive; set only one"))
		return
	}
	if !policySet && !policyFileSet {
		return
	}
	if policyFileSet {
		if err := validateAuditPolicyPath(a.PolicyFile); err != nil {
			res.Errors = append(res.Errors, field.Invalid(p.Child("policyFile"), a.PolicyFile, err.Error()))
		}
		return
	}
	res.Errors = append(res.Errors, auditPolicyErrors(a.Policy, p.Child("policy"))...)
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
