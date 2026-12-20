package profile

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"unicode"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/jsonx"

	"sigs.k8s.io/yaml"
)

// profileFile 是每个 profile 目录的清单文件。
const profileFile = "profile.yaml"

//go:embed all:base
var profilesFS embed.FS

// 模板逻辑名。它们是 profile.yaml 中 components.<name>.templates 的键，必须全局唯一，
// 这样才能用 Template/RenderTemplate 单参数定位。控制面没有静态 Pod 清单模板；
// 只有 local-proxy 仍使用静态 Pod。apiserver.flags 与 kubelet.config
// 只通过 RenderFlags/RenderConfig 按组件定位，不需要导出常量。
const (
	// 网络与负载均衡。这些组件的清单同样走 profile 模板，
	// 因此不存在任何手写 YAML 字符串拼接。
	TmplKubeRouterPodspec = "kube-router.podspec"
	// TmplKubeProxyPodspec 是 kube-proxy DaemonSet 的 Pod 定义。
	TmplKubeProxyPodspec = "kube-proxy.podspec"
	// TmplKubeProxyConfig 是 kube-proxy 的 KubeProxyConfiguration。
	TmplKubeProxyConfig = "kube-proxy.config"
	// TmplKubeRouterCNIConfig 是交给 kube-router 自己生成 CNI conflist 的基础模板。
	// kphase 只把它放进 ConfigMap；最终写入 /etc/cni/net.d 的是 kube-router。
	TmplKubeRouterCNIConfig = "kube-router.cni.config"
	TmplLocalProxyConfig    = "local-proxy.config"
	TmplLocalProxyManifest  = "local-proxy.manifest"
)

// 模板逻辑名后缀：RenderFlags/RenderConfig 依此在组件内定位模板。
// podspecSuffix 标识"Pod 模板"：它既能嵌进静态 Pod 清单（.manifest），也能被
// 集群级控制器（kube-router 的 DaemonSet，）直接反序列化成 PodSpec，
// 因此同一份 Pod 定义不会出现两处（手写 YAML 拼接是被禁止的）。
const (
	flagsSuffix    = ".flags"
	configSuffix   = ".config"
	podspecSuffix  = ".podspec"
	manifestSuffix = ".manifest"
)

// Component 是一个组件的 profile 条目。
//
// 只保留"渲染真正会读"的三项：argv 前缀与模板登记。
// flags/ports/healthPath 不进入 profile：flags 只被 Load 校验、模板才是唯一
// 事实来源；ports/healthPath 无人读取，容易与代码漂移（scheduler 的健康路径、
// etcd 的 quota 都对不上）。
type Component struct {
	// Args 是 argv 的位置参数前缀，通常就是组件二进制名。
	Args []string `json:"args,omitempty"`
	// Templates 是模板逻辑名（见 Tmpl* 常量）到相对路径的映射。
	Templates map[string]string `json:"templates,omitempty"`
}

// Profile 是一个 Kubernetes 小版本的组件配置 profile。
// Load 返回的 *Profile 是共享的只读对象，调用方不得修改其中的 map/slice。
type Profile struct {
	// Version 是 profile 版本，等于目录名（当前只有 base）。
	Version string `json:"version"`
	// Components 是组件名到组件配置的映射。
	Components map[string]Component `json:"components"`
}

// FlagsData 是 flags/config/静态 Pod 模板的渲染数据：kphase 在渲染某个节点的
// desired 状态时计算出的全部组件参数。字段名与模板中的占位符一一对应。
// 调用方（internal/render、internal/controlplane）负责把 cluster.yaml、节点身份和 BOM
// 组合成这里的值。
// CommonFlags 是每个组件模板数据共享的公共字段。
// 组件模板各自持有专属字段（见 APIServerFlags 等），共享的只有这几项。
type CommonFlags struct {
	Binary    string            // 组件二进制绝对路径 / absolute path of the component binary
	Image     string            // 静态 Pod 使用的镜像（含 tag） / image used by the static Pod (tag included)
	Hostname  string            // 节点名 / node name
	ExtraArgs map[string]string // 操作员的 extraArgs，覆盖同名默认 flag / operator extraArgs, overriding default flags of the same name
}

// 以下组件结构按模板的真实字段清单划分，避免共享数据袋导致 ExtraArgs
// 预填错组件、模板层无法隔离。
// 跨模板重复的字段（如 ClientCAFile 同时被 apiserver/controller-manager/kubelet
// 配置引用）是刻意的：各组件只依赖自己的结构，清单演进互不影响。

// APIServerFlags 是 kube-apiserver flags 模板的数据。
type APIServerFlags struct {
	CommonFlags
	AdvertiseAddress             string
	APIServerPort                int
	ServiceCIDR                  string
	ClusterDomain                string
	APIServerCertFile            string
	APIServerKeyFile             string
	ClientCAFile                 string
	KubeletClientCertFile        string
	KubeletClientKeyFile         string
	FrontProxyCACertFile         string
	FrontProxyClientCertFile     string
	FrontProxyClientKeyFile      string
	ServiceAccountPubFile        string
	ServiceAccountPrivateKeyFile string
	EtcdServers                  []string
	EtcdCAFile                   string
	EtcdCertFile                 string
	EtcdKeyFile                  string
	AuditEnabled                 bool
	AuditPolicyFile              string
	AuditLogFile                 string
	AuditMaxAge                  int
	AuditMaxBackup               int
	AuditMaxSize                 int
	AuditPolicy                  string
	EncryptionEnabled            bool
	EncryptionConfigFile         string
}

// ControllerManagerFlags 是 kube-controller-manager flags 模板的数据。
type ControllerManagerFlags struct {
	CommonFlags
	ControllerManagerKubeconfig  string
	ClusterCIDR                  string
	NodeCIDRMaskSize             int32
	ClusterSigningCertFile       string
	ClusterSigningKeyFile        string
	RootCAFile                   string
	ClientCAFile                 string
	FrontProxyCACertFile         string
	ServiceAccountPrivateKeyFile string
}

// SchedulerFlags 是 kube-scheduler flags 模板的数据。
type SchedulerFlags struct {
	CommonFlags
	SchedulerKubeconfig string
}

// EtcdFlags 是本机 etcd 成员（stacked/external 成员）flags 模板的数据。
// apiserver 访问 etcd 的客户端证书不在这里（见 APIServerFlags.EtcdCertFile）。
type EtcdFlags struct {
	CommonFlags
	EtcdName                     string
	EtcdDataDir                  string
	EtcdServerTrustedCAFile      string
	EtcdServerCertFile           string
	EtcdServerKeyFile            string
	EtcdPeerTrustedCAFile        string
	EtcdPeerCertFile             string
	EtcdPeerKeyFile              string
	EtcdListenClientURLs         []string
	EtcdAdvertiseClientURLs      []string
	EtcdListenPeerURLs           []string
	EtcdInitialAdvertisePeerURLs []string
	EtcdInitialCluster           []string
	EtcdInitialClusterState      string
	EtcdMetricsURLs              string
	EtcdSnapshotCount            int
	EtcdQuotaBackendBytes        int64
	EtcdAutoCompactionRetention  string
}

// KubeletFlags 是 kubelet flags 与 kubelet-config.yaml 模板共用的数据
// （两个模板引用同一份运行参数）。
type KubeletFlags struct {
	CommonFlags
	KubeletConfigFile        string
	KubeletKubeconfigFile    string
	BootstrapKubeconfigFile  string
	KubeletCertDir           string
	KubeletRootDir           string
	ContainerRuntimeEndpoint string
	NodeIP                   string
	KubeletClusterDNS        []string
	KubeletResolvConf        string
	// KubeletCgroupDriver 是 kubelet 使用的 cgroup 驱动：
	// 跟随 node.runtime.containerd.systemdCgroup，默认 systemd。
	KubeletCgroupDriver string
	// RegisterWithTaints 是 kubelet 注册节点时自带的污点：
	// 控制面节点默认带 node-role.kubernetes.io/control-plane:NoSchedule，
	// 再加上 cluster.hosts[].taints。
	RegisterWithTaints []string
	ClientCAFile       string
	ClusterDomain      string
}

// KubeProxyFlags 是 kube-proxy 的 config/flags/podspec 三个模板共用的数据。
type KubeProxyFlags struct {
	CommonFlags
	// KubeProxyMode 是 KubeProxyConfiguration.mode（ipvs/iptables/nftables）。
	KubeProxyMode string
	// KubeProxyScheduler 是 IPVS 调度器，仅 mode=ipvs 时写入配置。
	KubeProxyScheduler  string
	KubeProxyConfigFile string
	// KubeProxyKubeconfigFile 是容器内 ServiceAccount kubeconfig 的路径。
	KubeProxyKubeconfigFile string
	KubeProxyConfigMapName  string
	ClusterCIDR             string
	KubeProxyHealthzPort    uint16
	KubeProxyMetricsPort    uint16
}

// KubeRouterFlags 是 kube-router 的 flags/podspec 两个模板共用的数据。
type KubeRouterFlags struct {
	CommonFlags
	KubeRouterRunRouter      bool
	KubeRouterRunFirewall    bool
	KubeRouterKubeconfigFile string
	// KubeRouterConfigMapName 是挂载进 Pod 的 ConfigMap（含 SA kubeconfig，）。
	KubeRouterConfigMapName string
	// KubeRouterAutoMTU 表示由 kube-router 自动探测/设置 CNI MTU。
	KubeRouterAutoMTU bool
	// KubeRouterCNIConfFile 是 kube-router 自己写入的 CNI 配置路径。
	KubeRouterCNIConfFile string
	// KubeRouterCNIConfTemplateFile 是只读基础模板在容器内的路径。
	KubeRouterCNIConfTemplateFile string
	// KubeRouterHealthPort 是 kube-router 的健康检查端口（v2.4.1 的 --health-port，0=关闭）。
	KubeRouterHealthPort uint16
	// KubeRouterMetricsPort 是 kube-router 的指标端口（v2.4.1 的 --metrics-port，0=关闭）。
	KubeRouterMetricsPort   uint16
	KubeRouterClusterASN    int64
	KubeRouterEnableOverlay bool
	KubeRouterOverlayType   string
}

// FlagsCommoner 让每个组件结构共享 RenderFlags 需要的公共字段访问：
// ExtraArgs（覆盖默认 flag）与 Binary（argv[0] 默认值）。
// render 渲染控制面组件时也用它统一补 Binary/ExtraArgs，因此导出：
// 两处各写一份同构接口只会让"哪些结构被接受"的规则悄悄分叉。
type FlagsCommoner interface {
	FlagsCommon() *CommonFlags
}

// FlagsCommon 实现 FlagsCommoner：嵌入 CommonFlags 的组件结构自动满足。
func (c *CommonFlags) FlagsCommon() *CommonFlags { return c }

// LocalProxyBackend 是本地代理的一个 apiserver 后端。
type LocalProxyBackend struct {
	// Name 是 haproxy 的 server 名，取自 master 名，保证渲染确定。
	Name string
	// Address 是 apiserver 的 IP 或主机名。
	Address string
	// Port 是 apiserver 端口，默认 6443。
	Port int
}

// KubeRouterCNIData 是交给 kube-router 的 CNI 基础模板渲染数据。
// 节点相关的 PodCIDR/MTU 由 kube-router 自己填，kphase 不再按节点渲染 conflist。
type KubeRouterCNIData struct {
	// Name 是 CNI 网络名，固定为 kphase。
	Name string
	// MTU 是显式配置的 MTU；0 表示由 kube-router 自动探测，模板里省略该字段。
	MTU int
}

// LocalProxyData 是本地代理模板的渲染数据。
// 后端列表是唯一的变量，因此后端增删只会让"这一个文件"变化。
type LocalProxyData struct {
	Binary      string
	Image       string
	ConfigHash  string
	RestartedAt string
	ConfigFile  string
	ProxyPort   int
	StatsPort   int
	Backends    []LocalProxyBackend
}

// loadOnce 缓存唯一的 base profile（成功与失败都缓存）。
// 嵌入内容不会在进程内变化，因此不需要按 name 建 map，也不需要手写锁。
var loadOnce = sync.OnceValues(func() (*Profile, error) {
	const name = "base"
	data, err := fs.ReadFile(profilesFS, name+"/"+profileFile)
	if err != nil {
		return nil, fmt.Errorf("profile %q does not exist: %w", name, err)
	}
	p := &Profile{}
	if err := yaml.UnmarshalStrict(data, p); err != nil {
		return nil, fmt.Errorf("profile %s: failed to parse %s: %w", name, profileFile, err)
	}
	p.Version = name
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("profile %s: %w", name, err)
	}
	return p, nil
})

// Load 读取并校验唯一的 base profile。
// 解析成功的结果会被缓存；返回的对象是只读的。
func Load() (*Profile, error) { return loadOnce() }

// validate 检查 profile 的自洽性：模板文件存在、逻辑模板名全局唯一且后缀合法。
func (p *Profile) validate() error {
	if len(p.Components) == 0 {
		return fmt.Errorf("components must not be empty")
	}
	seenTemplate := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Components)) {
		c := p.Components[name]
		for _, logical := range slices.Sorted(maps.Keys(c.Templates)) {
			rel := c.Templates[logical]
			if logical == "" || rel == "" {
				return fmt.Errorf("component %s has an empty template entry", name)
			}
			if prev, ok := seenTemplate[logical]; ok {
				return fmt.Errorf("template logical name %q is registered by both component %s and %s", logical, prev, name)
			}
			seenTemplate[logical] = name
			if _, err := fs.Stat(profilesFS, p.Version+"/"+rel); err != nil {
				return fmt.Errorf("component %s template %s refers to missing file %s", name, logical, rel)
			}
			if !strings.HasSuffix(logical, flagsSuffix) && !strings.HasSuffix(logical, configSuffix) &&
				!strings.HasSuffix(logical, podspecSuffix) && !strings.HasSuffix(logical, manifestSuffix) {
				return fmt.Errorf("component %s template logical name %q must end with %s, %s, %s, or %s",
					name, logical, flagsSuffix, configSuffix, podspecSuffix, manifestSuffix)
			}
		}
	}
	return nil
}

// ComponentNames 返回全部组件名，已排序。
func (p *Profile) ComponentNames() []string { return slices.Sorted(maps.Keys(p.Components)) }

// Component 返回指定组件的配置。
func (p *Profile) Component(name string) (Component, error) {
	c, ok := p.Components[name]
	if !ok {
		return Component{}, fmt.Errorf("profile %s: unknown component %q (known components: %s)", p.Version, name, strings.Join(p.ComponentNames(), ", "))
	}
	return c, nil
}

// Template 返回模板逻辑名对应的模板源文件内容。
func (p *Profile) Template(name string) (string, error) {
	rel, err := p.templatePath(name)
	if err != nil {
		return "", err
	}
	data, err := fs.ReadFile(profilesFS, p.Version+"/"+rel)
	if err != nil {
		return "", fmt.Errorf("profile %s: failed to read template %s (%s): %w", p.Version, name, rel, err)
	}
	return string(data), nil
}

// templatePath 把逻辑模板名解析为相对路径。
func (p *Profile) templatePath(name string) (string, error) {
	for _, component := range p.ComponentNames() {
		if rel, ok := p.Components[component].Templates[name]; ok {
			return rel, nil
		}
	}
	return "", fmt.Errorf("profile %s: unknown template %q (known templates: %s)", p.Version, name, strings.Join(p.TemplateNames(), ", "))
}

// TemplateNames 返回全部模板逻辑名，已排序。
func (p *Profile) TemplateNames() []string {
	var out []string
	for _, component := range p.ComponentNames() {
		out = slices.AppendSeq(out, maps.Keys(p.Components[component].Templates))
	}
	slices.Sort(out)
	return out
}

// RenderTemplate 用 data 渲染逻辑模板 name。模板里的 map 迭代一律经过排序辅助函数，
// 因此同一份 data 的输出是确定的。
func (p *Profile) RenderTemplate(name string, data any) (string, error) {
	src, err := p.Template(name)
	if err != nil {
		return "", err
	}
	t, err := template.New(name).Funcs(p.funcMap(data)).Option("missingkey=error").Parse(src)
	if err != nil {
		return "", fmt.Errorf("profile %s: failed to parse template %s: %w", p.Version, name, err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("profile %s: failed to render template %s: %w", p.Version, name, err)
	}
	return buf.String(), nil
}

// funcMap 提供模板辅助函数。只登记模板真正用到的函数：没用过的辅助函数是
// 死代码，而且会让读者误以为模板支持 include/缩进拼接这类能力。
// taintKey/taintValue/taintEffect 把 cluster.yaml 里的 "key[=value]:Effect" 形式拆成
// KubeletConfiguration 的结构。解析统一走 clusterconfig（见 ParseTaint/LenientTaint）。
func taintKey(taint string) string {
	key, _, _ := clusterconfig.LenientTaint(taint)
	return key
}

func taintValue(taint string) string {
	_, value, _ := clusterconfig.LenientTaint(taint)
	return value
}

func taintEffect(taint string) string {
	_, _, effect := clusterconfig.LenientTaint(taint)
	return effect
}

func (p *Profile) funcMap(data any) template.FuncMap {
	return template.FuncMap{
		// flags 渲染组件 argv；管道给 argvSeq 变成 YAML 序列。
		"flags": func(component string) ([]string, error) {
			return p.RenderFlags(component, data)
		},
		"argvSeq":     argvSeq,
		"taintKey":    taintKey,
		"taintValue":  taintValue,
		"taintEffect": taintEffect,
		"join":        func(sep string, elems []string) string { return strings.Join(elems, sep) },
		"quote":       strconv.Quote,
	}
}

// RenderFlags 渲染组件的 flags 模板，返回完整 argv（argv[0] 是二进制）。
// data 是组件专属的模板数据（APIServerFlags/EtcdFlags/...）：只有嵌入
// CommonFlags 的结构才被接受，ExtraArgs 与 Binary 默认值从公共部分读取。
// 处理顺序：
// 1. 渲染组件登记的 .flags 模板，按行切成 argv；
// 2. 丢弃与 extraArgs 同名的默认 flag（extraArgs 覆盖，避免 StringSlice 之类的 flag
// 被追加两次）；
// 3. 拒绝不支持的 flag（模板默认值和 extraArgs 都检查）；
// 4. 追加排序后的 extraArgs。
//
// 模板派生的值（etcd endpoints、criSocket、dataDir、审计路径……）与 extraArgs
// 走同一条 validateFlagValue：它们同样来自 cluster.yaml，含空白时会被
// argv/ExecStart 的按空白切分拆成两个参数，组件拿到的是残缺的值。
func (p *Profile) RenderFlags(component string, data any) ([]string, error) {
	c, err := p.Component(component)
	if err != nil {
		return nil, err
	}
	name, err := p.flagsTemplateName(component)
	if err != nil {
		return nil, err
	}
	common := flagsCommonOf(data)
	if common == nil {
		return nil, fmt.Errorf("profile %s: template %s requires component data embedding CommonFlags (%T does not)", p.Version, name, data)
	}
	extraArgs := common.ExtraArgs
	if common.Binary == "" {
		common.Binary = binaryOf(c, component)
	}
	rendered, err := p.RenderTemplate(name, data)
	if err != nil {
		return nil, err
	}
	lines := splitArgs(rendered)
	if len(lines) == 0 {
		return nil, fmt.Errorf("profile %s: template %s rendered no argv", p.Version, name)
	}
	if strings.ContainsAny(lines[0], " \t") {
		return nil, fmt.Errorf("profile %s component %s: template %s has whitespace in binary path %q; argv is split on whitespace and would be broken into two arguments",
			p.Version, component, name, lines[0])
	}
	out := make([]string, 0, len(lines)+len(extraArgs))
	out = append(out, lines[0])
	for _, arg := range lines[1:] {
		flag, ok := flagNameOf(arg)
		if !ok {
			return nil, fmt.Errorf("profile %s: template %s rendered invalid argument %q", p.Version, name, arg)
		}
		if err := validateFlagName(flag); err != nil {
			return nil, fmt.Errorf("profile %s component %s: %w", p.Version, component, err)
		}
		if _, overridden := extraArgs[flag]; overridden {
			continue
		}
		if _, value, hasValue := strings.Cut(arg, "="); hasValue {
			if err := validateFlagValue(flag, value); err != nil {
				return nil, fmt.Errorf("profile %s component %s: template %s: %w", p.Version, component, name, err)
			}
		}
		out = append(out, arg)
	}
	extra, err := extraFlags(extraArgs)
	if err != nil {
		return nil, fmt.Errorf("profile %s component %s: %w", p.Version, component, err)
	}
	out = append(out, extra...)
	return out, nil
}

// flagsCommonOf 取组件数据的公共字段；只接受指针形态（值拷贝上改 Binary
// 会丢失，模板数据一律按指针传递）。
func flagsCommonOf(data any) *CommonFlags {
	if c, ok := data.(FlagsCommoner); ok {
		return c.FlagsCommon()
	}
	return nil
}

// RenderConfig 渲染组件的配置文件模板（kubelet）。
// data 是组件专属模板数据（KubeletFlags），与 RenderFlags 同一套约束。
func (p *Profile) RenderConfig(component string, data any) (string, error) {
	name, err := p.configTemplateName(component)
	if err != nil {
		return "", err
	}
	return p.RenderTemplate(name, data)
}

// flagsTemplateName 返回组件登记的 .flags 模板逻辑名。
func (p *Profile) flagsTemplateName(component string) (string, error) {
	return p.singleTemplate(component, flagsSuffix)
}

// configTemplateName 返回组件登记的 .config 模板逻辑名。
func (p *Profile) configTemplateName(component string) (string, error) {
	return p.singleTemplate(component, configSuffix)
}

// singleTemplate 在组件内按后缀找唯一的模板逻辑名。
func (p *Profile) singleTemplate(component, suffix string) (string, error) {
	c, err := p.Component(component)
	if err != nil {
		return "", err
	}
	var found []string
	for name := range c.Templates {
		if strings.HasSuffix(name, suffix) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	switch len(found) {
	case 0:
		return "", fmt.Errorf("profile %s: component %s has no %s template", p.Version, component, suffix)
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("profile %s: component %s registers multiple %s templates: %s", p.Version, component, suffix, strings.Join(found, ", "))
	}
}

// binaryOf 返回组件 argv 的二进制名：优先用 Args[0]，否则用组件名。
func binaryOf(c Component, component string) string {
	if len(c.Args) > 0 && c.Args[0] != "" {
		return c.Args[0]
	}
	return component
}

// flagNameOf 解析 argv 元素里的 flag 名。
func flagNameOf(arg string) (string, bool) {
	if !strings.HasPrefix(arg, "--") {
		return "", false
	}
	name := strings.TrimPrefix(arg, "--")
	if i := strings.IndexByte(name, '='); i >= 0 {
		name = name[:i]
	}
	return name, true
}

// validateFlagName 校验 flag 名。规则来自 internal/config，保证
// `config validate` 通过的名字在渲染阶段也一定通过，不会晚失败。
func validateFlagName(name string) error {
	return clusterconfig.ValidateExtraArgName(name)
}

// validateFlagValue 校验 flag 值：不能含空白（会破坏 argv 切分）。
func validateFlagValue(flag, value string) error {
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return fmt.Errorf("flag --%s has value %q containing whitespace; argv/ExecStart is split on whitespace, use a value without whitespace", flag, value)
	}
	return nil
}

// argvSeq 把 argv 转成 YAML 流式序列（JSON 是 YAML 的子集），供静态 Pod 清单的
// command 使用。入参是 flags 函数返回的 []string。
func argvSeq(v any) (string, error) {
	flags, ok := v.([]string)
	if !ok {
		return "", fmt.Errorf("argvSeq: unsupported type %T (expected []string returned by flags)", v)
	}
	return jsonArray(flags)
}

// jsonArray 用 JSON 编码字符串数组，关闭 HTML 转义以保证输出稳定可读。
func jsonArray(items []string) (string, error) {
	data, err := jsonx.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("failed to encode YAML sequence: %w", err)
	}
	return string(data), nil
}

// splitArgs 把模板输出切成 argv：去掉空行和行首尾空白。
func splitArgs(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

// extraFlags 把 extraArgs 渲染成排序后的 --k=v 列表。
// 空值是错误而不是"静默丢弃"：config validate 已拒绝空值（布尔 flag 请写 true），
// 渲染阶段再遇到只可能来自未校验的路径，静默丢掉会让运维以为 flag 生效了。
func extraFlags(extra map[string]string) ([]string, error) {
	out := make([]string, 0, len(extra))
	for _, flag := range slices.Sorted(maps.Keys(extra)) {
		if err := validateFlagName(flag); err != nil {
			return nil, err
		}
		value := extra[flag]
		if value == "" {
			return nil, fmt.Errorf("flag --%s has an empty value: empty values are silently dropped; write true for boolean flags", flag)
		}
		if err := validateFlagValue(flag, value); err != nil {
			return nil, err
		}
		out = append(out, "--"+flag+"="+value)
	}
	return out, nil
}
