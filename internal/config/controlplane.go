package config

import "github.com/onmk613/kphase/internal/constants"

// KubeVIPInterfaceAuto 让 kube-vip 自动选择默认路由网卡。
const (
	KubeVIPInterfaceAuto = "auto"
)

// kube-vip 健康检查的默认值。
const (
	DefaultKubeVIPHealthCheckPeriodSeconds    = 5
	DefaultKubeVIPHealthCheckTimeoutSeconds   = 3
	DefaultKubeVIPHealthCheckFailureThreshold = 3
)

// KubeVIPSpec 配置 controlPlane.kubeVip：由 kphase 托管的 kube-vip
// （默认 ARP + leader election）。
// Enabled=true 时在每台 master 上部署 kube-vip 并绑定 Address；未启用时由用户自备
// 外部 LB/DNS，或回退到第一台 master。
type KubeVIPSpec struct {
	// Enabled 是否由 kphase 在 master 上部署 kube-vip。
	Enabled bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	// Version 是 kube-vip 二进制的版本覆盖；为空时使用 BOM 默认版本。
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	// Address 是 kube-vip 绑定的 IPv4 VIP；启用时必填。
	Address string `json:"address,omitempty" yaml:"address,omitempty"`
	// Interface 是绑定 VIP 的网卡；auto 表示省略该字段，让 kube-vip 自动选择默认路由网卡。
	Interface string `json:"interface,omitempty" yaml:"interface,omitempty"`
	// HealthCheck 探测本机 apiserver 的 /readyz；默认开启。
	HealthCheck *KubeVIPHealthCheckSpec `json:"healthCheck,omitempty" yaml:"healthCheck,omitempty"`
	// ExtraArgs 是透传给 kube-vip manager 的额外 CLI flag。
	ExtraArgs map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}

// KubeVIPHealthCheckSpec 配置 kube-vip 的控制面健康检查。
type KubeVIPHealthCheckSpec struct {
	Enabled          *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	PeriodSeconds    int   `json:"periodSeconds,omitempty" yaml:"periodSeconds,omitempty"`
	TimeoutSeconds   int   `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
	FailureThreshold int   `json:"failureThreshold,omitempty" yaml:"failureThreshold,omitempty"`
}

// EffectiveInterface 返回 kube-vip 配置里应写入的网卡名；auto/空返回空串，
// 让 kube-vip 使用默认路由网卡并监控其变化。
func (s *KubeVIPSpec) EffectiveInterface() string {
	if s == nil {
		return ""
	}
	if s.Interface == "" || s.Interface == KubeVIPInterfaceAuto {
		return ""
	}
	return s.Interface
}

// HealthCheckEnabled 报告健康检查是否启用；未显式关闭时默认开启。
func (s *KubeVIPSpec) HealthCheckEnabled() bool {
	if s == nil || s.HealthCheck == nil || s.HealthCheck.Enabled == nil {
		return true
	}
	return *s.HealthCheck.Enabled
}

// HealthCheckPeriodSeconds 返回健康检查周期。
func (s *KubeVIPSpec) HealthCheckPeriodSeconds() int {
	if s == nil || s.HealthCheck == nil || s.HealthCheck.PeriodSeconds <= 0 {
		return DefaultKubeVIPHealthCheckPeriodSeconds
	}
	return s.HealthCheck.PeriodSeconds
}

// HealthCheckTimeoutSeconds 返回单次健康检查超时。
func (s *KubeVIPSpec) HealthCheckTimeoutSeconds() int {
	if s == nil || s.HealthCheck == nil || s.HealthCheck.TimeoutSeconds <= 0 {
		return DefaultKubeVIPHealthCheckTimeoutSeconds
	}
	return s.HealthCheck.TimeoutSeconds
}

// HealthCheckFailureThreshold 返回连续失败多少次后放弃领导权。
func (s *KubeVIPSpec) HealthCheckFailureThreshold() int {
	if s == nil || s.HealthCheck == nil || s.HealthCheck.FailureThreshold <= 0 {
		return DefaultKubeVIPHealthCheckFailureThreshold
	}
	return s.HealthCheck.FailureThreshold
}

// PKISpec 配置证书颁发机构。
type PKISpec struct {
	KeyAlgorithm         string         `json:"keyAlgorithm,omitempty" yaml:"keyAlgorithm,omitempty"`
	CAValidity           Duration       `json:"caValidity,omitzero" yaml:"caValidity,omitempty"`
	CertValidity         Duration       `json:"certValidity,omitzero" yaml:"certValidity,omitempty"`
	ExternalCA           ExternalCASpec `json:"externalCA,omitempty" yaml:"externalCA,omitempty"`
	ExternalFrontProxyCA ExternalCASpec `json:"externalFrontProxyCA,omitempty" yaml:"externalFrontProxyCA,omitempty"`
	ExternalEtcdCA       ExternalCASpec `json:"externalEtcdCA,omitempty" yaml:"externalEtcdCA,omitempty"`
}

// ExternalCASpec 允许导入企业 CA。
type ExternalCASpec struct {
	CertFile string `json:"certFile,omitempty" yaml:"certFile,omitempty"`
	KeyFile  string `json:"keyFile,omitempty" yaml:"keyFile,omitempty"`
}

// EtcdSpec 配置 etcd。
// 没有 type：external 任一字段非空即视为外部 etcd，否则使用本地 etcd。
type EtcdSpec struct {
	Local    LocalEtcdSpec    `json:"local,omitempty" yaml:"local,omitempty"`
	External ExternalEtcdSpec `json:"external,omitempty" yaml:"external,omitempty"`
}

// IsExternal 报告是否使用外部 etcd。
func (s EtcdSpec) IsExternal() bool { return s.External.Configured() }

// Mode 返回 local 或 external，用于状态/选择物料。
func (s EtcdSpec) Mode() string {
	if s.IsExternal() {
		return EtcdExternal
	}
	return EtcdLocal
}

// LocalEtcdSpec 是 kphase 托管的 etcd。
type LocalEtcdSpec struct {
	// Version 是 etcd 二进制的版本覆盖；为空时使用 BOM 默认版本。
	Version   string            `json:"version,omitempty" yaml:"version,omitempty"`
	DataDir   string            `json:"dataDir,omitempty" yaml:"dataDir,omitempty"`
	ExtraArgs map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}

// ExternalEtcdSpec 描述外部 etcd 集群。
type ExternalEtcdSpec struct {
	Endpoints []string `json:"endpoints,omitempty" yaml:"endpoints,omitempty"`
	CAFile    string   `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	CertFile  string   `json:"certFile,omitempty" yaml:"certFile,omitempty"`
	KeyFile   string   `json:"keyFile,omitempty" yaml:"keyFile,omitempty"`
}

// Configured 报告用户是否填写了 external etcd 字段。
func (s ExternalEtcdSpec) Configured() bool {
	return len(s.Endpoints) > 0 || s.CAFile != "" || s.CertFile != "" || s.KeyFile != ""
}

// ControlPlaneSpec 汇总控制平面、PKI、etcd、组件参数与访问入口。
type ControlPlaneSpec struct {
	PKI               PKISpec       `json:"pki,omitempty" yaml:"pki,omitempty"`
	Etcd              EtcdSpec      `json:"etcd,omitempty" yaml:"etcd,omitempty"`
	Audit             AuditSpec     `json:"audit,omitempty" yaml:"audit,omitempty"`
	APIServer         APIServerSpec `json:"apiServer,omitempty" yaml:"apiServer,omitempty"`
	ControllerManager ExtraArgsSpec `json:"controllerManager,omitempty" yaml:"controllerManager,omitempty"`
	Scheduler         ExtraArgsSpec `json:"scheduler,omitempty" yaml:"scheduler,omitempty"`
	// Endpoint 是集群稳定 API 入口的完整 URL（https://host:port），供 worker、
	// DaemonSet、join、cluster-info 与外部客户端使用。
	Endpoint string `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	// KubeVIP 由 kphase 托管的控制面 VIP；启用时 master 上部署 kube-vip 并绑定
	// kubeVip.address。master 本机组件固定访问 127.0.0.1:<apiServer.port>。
	KubeVIP  *KubeVIPSpec `json:"kubeVip,omitempty" yaml:"kubeVip,omitempty"`
	CertSANs []string     `json:"certSANs,omitempty" yaml:"certSANs,omitempty"`
}

// APIServerSpec 配置 kube-apiserver。
// Port 是唯一允许调整的监听参数：secure-port 只有这一个入口，写进
// apiServer.extraArgs 会被保留 flag 校验拒绝。
type APIServerSpec struct {
	// Port 是 kube-apiserver 的 HTTPS 监听端口，默认 6443。
	// master 上的本机 kubeconfig 与 kube-vip 健康检查都使用这个端口；kube-vip
	// 管理的 VIP 端口也必须与它相同。
	Port      int               `json:"port,omitzero" yaml:"port,omitempty"`
	ExtraArgs map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}

// APIServerPort 返回生效的 kube-apiserver 端口；未设置时使用默认 6443。
func (c *Cluster) APIServerPort() int {
	if c == nil || c.ControlPlane.APIServer.Port <= 0 {
		return constants.APIServerPort
	}
	return c.ControlPlane.APIServer.Port
}

// ExtraArgsSpec 承载用户提供的组件参数。
type ExtraArgsSpec struct {
	ExtraArgs map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}

// KubeVIPEnabled 报告是否由 kphase 在 master 上部署 kube-vip。
func (s ControlPlaneSpec) KubeVIPEnabled() bool {
	return s.KubeVIP != nil && s.KubeVIP.Enabled
}

// AuditSpec 配置 apiserver 审计。
// Policy 与 PolicyFile 二选一，都为空时使用内置默认策略；Enabled 缺省为 true，
// 保持安全默认。
type AuditSpec struct {
	Enabled      *bool `json:"enabled,omitzero" yaml:"enabled,omitempty"`
	LogMaxAge    *int  `json:"logMaxAge,omitzero" yaml:"logMaxAge,omitempty"`
	LogMaxBackup *int  `json:"logMaxBackup,omitzero" yaml:"logMaxBackup,omitempty"`
	LogMaxSize   *int  `json:"logMaxSize,omitzero" yaml:"logMaxSize,omitempty"`
	// Policy 是完整的 audit.k8s.io/v1 Policy YAML；为空时使用内置默认策略。
	Policy string `json:"policy,omitempty" yaml:"policy,omitempty"`
	// PolicyFile 是保存完整 audit.k8s.io/v1 Policy YAML 的文件绝对路径，
	// 与 Policy 二选一。文件在每台 master 上用于渲染/摘要时读取，实际内容参与
	// 摘要；普通配置解析不读取它，因此 worker 与打包机不需要这份 master 本机文件。
	PolicyFile string `json:"policyFile,omitempty" yaml:"policyFile,omitempty"`
}

// IsEnabled 报告审计是否开启；未显式配置时默认开启。
func (s AuditSpec) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// MaxAge 返回审计日志保留天数。
func (s AuditSpec) MaxAge() int {
	if s.LogMaxAge == nil {
		return constants.DefaultAuditMaxAge
	}
	return *s.LogMaxAge
}

// MaxBackup 返回审计日志最大备份数。
func (s AuditSpec) MaxBackup() int {
	if s.LogMaxBackup == nil {
		return constants.DefaultAuditMaxBackup
	}
	return *s.LogMaxBackup
}

// MaxSize 返回单个审计日志文件的最大 MiB 数。
func (s AuditSpec) MaxSize() int {
	if s.LogMaxSize == nil {
		return constants.DefaultAuditMaxSize
	}
	return *s.LogMaxSize
}
