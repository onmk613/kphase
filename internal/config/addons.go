package config

// AddonsSpec 配置内置附加组件。
type AddonsSpec struct {
	CoreDNS CoreDNSSpec `json:"coredns,omitempty" yaml:"coredns,omitempty"`
}

// CoreDNSSpec 配置 coredns 附加组件。
// CoreDNS 的配置主体是 Corefile，用户扩展放在受管区块之外；这里只暴露一个
// 进程级、且确实只能通过 CLI 设置的开关（-quiet），不开放通用 extraArgs。
// 注意：CoreDNS 没有 -log-format 之类的进程日志格式 flag，不要加回来。
type CoreDNSSpec struct {
	Enabled *bool `json:"enabled,omitzero" yaml:"enabled,omitempty"`
	// Version 是 CoreDNS 的版本覆盖；Image 是完整的镜像引用覆盖。
	// 为空时使用 BOM 默认值。
	Version  string   `json:"version,omitempty" yaml:"version,omitempty"`
	Image    string   `json:"image,omitempty" yaml:"image,omitempty"`
	Replicas *int32   `json:"replicas,omitzero" yaml:"replicas,omitempty"`
	Upstream []string `json:"upstream,omitempty" yaml:"upstream,omitempty"`
	Hosts    []string `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	// Quiet 关闭 CoreDNS 启动时的版本/初始化输出。
	Quiet bool `json:"quiet,omitzero" yaml:"quiet,omitempty"`
}
