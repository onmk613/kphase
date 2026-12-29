package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// registryHostPattern 限定 registries.mirrors/configs 的键：域名或 IPv4，
// 可选端口。这些键会直接拼进 containerd certs.d 的目录名，含 "/"、".." 或
// 空白的键会写出目录树之外。
var registryHostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

// registryMirrorPattern 限定 mirror URL：scheme + host[:port]，不允许路径、
// 查询串、userinfo 与空白。mirror 会原样写进 hosts.toml 的 [host."..."]，
// containerd 只按 host 级别匹配 mirror，带路径的写法只会被当成另一个 host。
var registryMirrorPattern = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)

func validateRuntime(res *ValidationResult, c *Cluster, spec *field.Path) {
	p := spec.Child("runtime")
	validateVersionOverride(res, p.Child("containerd", "version"), c.Worker.Runtime.Containerd.Version)
	validateVersionOverride(res, p.Child("runc", "version"), c.Worker.Runtime.Runc.Version)
	validateVersionOverride(res, p.Child("cniPlugins", "version"), c.Worker.Runtime.CNIPlugins.Version)
	validateVersionOverride(res, p.Child("pause", "version"), c.Worker.Runtime.Pause.Version)
	validateImageReference(res, p.Child("pause", "image"), c.Worker.Runtime.Pause.Image)
	if patch := strings.TrimSpace(c.Worker.Runtime.Containerd.ConfigPatch); patch != "" {
		validateContainerdConfigPatch(res, p.Child("containerd", "configPatch"), patch)
	}
	validateDataDir(res, p.Child("containerd", "root"), c.Worker.Runtime.Containerd.Root)
	registries := c.Worker.Runtime.Containerd.Registries
	mirrors := p.Child("containerd", "registries", "mirrors")
	for _, host := range slices.Sorted(maps.Keys(registries.Mirrors)) {
		if err := validateRegistryHost(host); err != nil {
			res.Errors = append(res.Errors, field.Invalid(mirrors.Key(host), host, err.Error()))
		}
		for i, m := range registries.Mirrors[host] {
			if err := validateRegistryMirror(m); err != nil {
				res.Errors = append(res.Errors, field.Invalid(mirrors.Key(host).Index(i), m, err.Error()))
			}
		}
	}
	configs := p.Child("containerd", "registries", "configs")
	for _, host := range slices.Sorted(maps.Keys(registries.Configs)) {
		auth := registries.Configs[host]
		key := configs.Key(host)
		if err := validateRegistryHost(host); err != nil {
			res.Errors = append(res.Errors, field.Invalid(key, host, err.Error()))
		}
		// 认证按 Basic 头渲染，只写一半会在运行期 401：
		// 要么都给，要么都不给（只用 CA / skipVerify 的仓库不受影响）。
		if (auth.Username == "") != (auth.Password == "") {
			res.Errors = append(res.Errors, field.Invalid(key, host,
				"username and password must be set together (setting only one makes containerd authentication fail)"))
		}
	}
}

func validateRegistryHost(host string) error {
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("registry host must not be empty")
	}
	if strings.TrimSpace(host) != host {
		return fmt.Errorf("registry host must not contain surrounding whitespace")
	}
	if strings.Contains(host, "..") {
		return fmt.Errorf("registry host must not contain \"..\"")
	}
	if !registryHostPattern.MatchString(host) {
		return fmt.Errorf("registry host must be a domain or IPv4 with an optional port, e.g. registry.example.com:5000")
	}
	return nil
}

// validateRegistryMirror 校验一个 mirror URL：必须是 http(s)://host[:port]，
// 不能带路径、查询串或空白。
func validateRegistryMirror(raw string) error {
	if raw == "" {
		return fmt.Errorf("mirror must not be empty")
	}
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("mirror must not contain surrounding whitespace")
	}
	if !registryMirrorPattern.MatchString(raw) {
		return fmt.Errorf("mirror must be an http(s) host[:port] without a path, e.g. https://mirror.example.com:5000")
	}
	// 正则只限定 1–5 位数字；端口范围在这里补上。host 部分不含 ":"，
	// 因此去掉 scheme 之后最后一个 ":" 之后一定是端口。
	hostPort := strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	if i := strings.LastIndexByte(hostPort, ':'); i >= 0 {
		if port, err := strconv.Atoi(hostPort[i+1:]); err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("mirror port %q is out of range (1-65535)", hostPort[i+1:])
		}
	}
	return nil
}

// reservedContainerdPatchKey 描述 containerd.configPatch 不允许覆盖的一个键。
// display 是错误信息里的键名（TOML 点路径）；path 是解析后的嵌套 map 路径。
type reservedContainerdPatchKey struct {
	display string
	path    []string
	reason  string
}

// reservedContainerdPatchKeys 是 containerd.configPatch 不允许覆盖的键，按渲染写入
// 的 containerd 1.x schema 形式（见 render.RenderContainerdConfig）。它们决定
// containerd 把数据写到哪里、用哪个 cgroup 驱动、用哪个 pause 镜像——这些值
// 必须与 worker.runtime.containerd 的结构化字段、kubelet 的 cgroupDriver 和离线
// 物料保持一致，覆盖只会让节点起不来或 Pod 无法创建。
// 切片按 display 键排序，保证校验错误顺序确定。
var reservedContainerdPatchKeys = []reservedContainerdPatchKey{
	{
		`plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options.SystemdCgroup`,
		[]string{"plugins", "io.containerd.grpc.v1.cri", "containerd", "runtimes", "runc", "options", "SystemdCgroup"},
		"use worker.runtime.containerd.systemdCgroup (it must match kubelet's cgroupDriver)",
	},
	{
		`plugins."io.containerd.grpc.v1.cri".sandbox_image`,
		[]string{"plugins", "io.containerd.grpc.v1.cri", "sandbox_image"},
		"determined by the BOM pause image; use worker.runtime.pause.image to change the image",
	},
	{`root`, []string{"root"}, "use worker.runtime.containerd.root (path logic depends on it)"},
	{`version`, []string{"version"}, "fixed to 2 (containerd configuration schema version)"},
}

// validateContainerdConfigPatch 解析 TOML 补丁并拒绝保留键。
func validateContainerdConfigPatch(res *ValidationResult, p *field.Path, patch string) {
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(patch), &parsed); err != nil {
		res.Errors = append(res.Errors, field.Invalid(p, patch, "invalid TOML: "+err.Error()))
		return
	}
	for _, key := range reservedContainerdPatchKeys {
		if !nestedMapHas(parsed, key.path) {
			continue
		}
		res.Errors = append(res.Errors, field.Forbidden(p.Key(key.display),
			"this key is managed by kphase and cannot be overridden via configPatch: "+key.reason))
	}
}

// nestedMapHas 报告 nested map 是否含有给定的键路径。
func nestedMapHas(m map[string]any, keys []string) bool {
	cur := m
	for i, k := range keys {
		v, ok := cur[k]
		if !ok {
			return false
		}
		if i == len(keys)-1 {
			return true
		}
		next, ok := v.(map[string]any)
		if !ok {
			return false
		}
		cur = next
	}
	return false
}

// reservedKubeletConfigPatch 是 kubelet.configPatch 不允许覆盖的顶层键：
// 它们决定 apiserver 如何认证到 kubelet、kubelet 读哪份配置/凭据，
// 以及 kphase 的健康检查与 apiserver 的 exec 通道依赖的端口与地址。
// 这些值不是“调优”，覆盖会直接拆掉安全基线或让 kphase 的接线失效。
var reservedKubeletConfigPatch = map[string]string{
	"authentication":           "fixed to x509 + webhook (security baseline)",
	"authorization":            "fixed to Webhook (security baseline)",
	"cgroupDriver":             "determined by worker.runtime",
	"clusterDomain":            "determined by cluster.network.dnsDomain",
	"containerRuntimeEndpoint": "determined by worker.runtime",
	"healthzBindAddress":       "fixed to 127.0.0.1 (kphase health checks go through localhost)",
	"healthzPort":              "fixed to 10248 (kphase health check port)",
	"port":                     "fixed to 10250 (apiserver exec/logs/port-forward channel)",
	"readOnlyPort":             "fixed to 0 (read-only port disabled)",
	"serverTLSBootstrap":       "fixed to true (kubelet serving certificates are issued via CSR and verified by the apiserver --kubelet-certificate-authority)",
	"staticPodPath":            "fixed to /etc/kubernetes/manifests",
	"staticPodURL":             "fixed to unset (static pods come only from the local manifests directory)",
}

func validateKubelet(res *ValidationResult, c *Cluster, spec *field.Path) {
	validateDataDir(res, spec.Child("kubelet", "rootDir"), c.Worker.Kubelet.RootDir)
	patch := spec.Child("kubelet", "configPatch")
	for _, key := range slices.Sorted(maps.Keys(c.Worker.Kubelet.ConfigPatch)) {
		if reason := reservedKubeletConfigPatch[key]; reason != "" {
			res.Errors = append(res.Errors, field.Forbidden(
				patch.Key(key),
				"this field is managed by kphase and cannot be overridden via configPatch: "+reason))
		}
	}
}

func validateHostInit(res *ValidationResult, c *Cluster, spec *field.Path) {
	p := spec
	for i, m := range c.Node.KernelModules {
		key := p.Child("kernelModules").Index(i)
		name := strings.TrimSpace(m)
		if name == "" {
			res.Errors = append(res.Errors, field.Invalid(key, m, "module name must not be empty"))
			continue
		}
		if name != m {
			res.Errors = append(res.Errors, field.Invalid(key, m, "module name must not contain surrounding whitespace"))
		}
		if strings.ContainsAny(name, " \t\n/") {
			res.Errors = append(res.Errors, field.Invalid(key, m, "module name must not contain whitespace or path separators"))
		}
		// modprobe 把以 "-" 开头的参数当选项："-r xxx" 会变成"卸载 xxx"。
		if strings.HasPrefix(name, "-") {
			res.Errors = append(res.Errors, field.Invalid(key, m, "module name must not start with '-' (modprobe would treat it as an option)"))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.Node.Sysctls)) {
		v := c.Node.Sysctls[k]
		if err := ValidateSysctlKey(k); err != nil {
			res.Errors = append(res.Errors, field.Invalid(p.Child("sysctls").Key(k), k, err.Error()))
		}
		// 值会同时写进 /proc/sys 与 sysctl.d；换行会注入额外的配置行。
		if strings.ContainsAny(v, "\n\r\x00") {
			res.Errors = append(res.Errors, field.Invalid(p.Child("sysctls").Key(k), v, "must not contain newlines or NUL"))
		}
	}
}

// ValidateSysctlKey 校验 sysctls 的键：只允许点或斜杠分隔的字母数字、
// 下划线与连字符，禁止空段、".." 与绝对路径。applier 会把点替换成斜杠后
// 拼到 /proc/sys 下，键里一旦出现 ".." 就能写出该目录。
func ValidateSysctlKey(key string) error {
	if key == "" {
		return fmt.Errorf("sysctl key must not be empty")
	}
	if strings.TrimSpace(key) != key {
		return fmt.Errorf("sysctl key must not contain surrounding whitespace")
	}
	if strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") ||
		strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".") || strings.Contains(key, "//") {
		return fmt.Errorf("sysctl key must not be absolute or contain empty segments")
	}
	if strings.Contains(key, "..") {
		return fmt.Errorf("sysctl key must not contain \"..\"")
	}
	if !strings.ContainsAny(key, "./") {
		return fmt.Errorf("sysctl key must be namespaced, e.g. net.ipv4.ip_forward")
	}
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '/', r == '_', r == '-':
		default:
			return fmt.Errorf("sysctl key %q contains invalid character %q", key, r)
		}
	}
	if slices.Contains(strings.FieldsFunc(key, func(r rune) bool { return r == '.' || r == '/' }), "") {
		return fmt.Errorf("sysctl key must not contain empty segments")
	}
	return nil
}
