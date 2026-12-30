package config

// NodeSpec 配置节点本地的基线：内核模块、sysctl 与钩子。这些值按节点不同，
// 不属于 sharedConfigDigest；只带 worker 角色执行的 runtime/kubelet 在
// WorkerSpec 中配置。KernelModules / Sysctls 都是追加项：生效值会与默认集合
// 合并，sysctls 同名键以这里配置的值为准。
type NodeSpec struct {
	KernelModules []string          `json:"kernelModules,omitempty" yaml:"kernelModules,omitempty"`
	Sysctls       map[string]string `json:"sysctls,omitempty" yaml:"sysctls,omitempty"`
	Hooks         HooksSpec         `json:"hooks,omitempty" yaml:"hooks,omitempty"`
}

// HooksSpec 列出在预定义时点运行的用户钩子。钩子按节点执行，可按节点不同。
type HooksSpec struct {
	PreHostInit []string `json:"preHostInit,omitempty" yaml:"preHostInit,omitempty"`
	PostRuntime []string `json:"postRuntime,omitempty" yaml:"postRuntime,omitempty"`
	PostInstall []string `json:"postInstall,omitempty" yaml:"postInstall,omitempty"`
}

// WorkerSpec 配置带 worker 角色的节点上的运行时与 kubelet。混合 master
// ([master, worker]) 同时拥有 WorkerSpec；纯控制面 master 不执行这两个 phase。
type WorkerSpec struct {
	Runtime RuntimeSpec `json:"runtime,omitempty" yaml:"runtime,omitempty"`
	Kubelet KubeletSpec `json:"kubelet,omitempty" yaml:"kubelet,omitempty"`
}

// RuntimeSpec 配置 worker 节点上的容器运行时组件。kphase 只支持托管的
// containerd；runc、CNI 插件与 pause 镜像的版本单独覆盖。
type RuntimeSpec struct {
	Containerd ContainerdSpec `json:"containerd,omitempty" yaml:"containerd,omitempty"`
	Runc       RuncSpec       `json:"runc,omitempty" yaml:"runc,omitempty"`
	CNIPlugins CNIPluginsSpec `json:"cniPlugins,omitempty" yaml:"cniPlugins,omitempty"`
	Pause      PauseSpec      `json:"pause,omitempty" yaml:"pause,omitempty"`
}

// RuncSpec 配置 runc 的版本覆盖。
type RuncSpec struct {
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
}

// CNIPluginsSpec 配置 CNI 插件二进制的版本覆盖。
type CNIPluginsSpec struct {
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
}

// PauseSpec 配置 sandbox（pause）镜像的版本与完整镜像引用覆盖。
type PauseSpec struct {
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	Image   string `json:"image,omitempty" yaml:"image,omitempty"`
}

// ContainerdSpec 配置托管的 containerd。
type ContainerdSpec struct {
	// Version 是 containerd 二进制的版本覆盖；为空时使用 BOM 默认版本。
	Version       string         `json:"version,omitempty" yaml:"version,omitempty"`
	Root          string         `json:"root,omitempty" yaml:"root,omitempty"`
	SystemdCgroup *bool          `json:"systemdCgroup,omitzero" yaml:"systemdCgroup,omitempty"`
	Registries    RegistriesSpec `json:"registries,omitempty" yaml:"registries,omitempty"`
	ConfigPatch   string         `json:"configPatch,omitempty" yaml:"configPatch,omitempty"`
}

// RegistriesSpec 是镜像仓库 mirror 与认证配置。
type RegistriesSpec struct {
	Mirrors map[string][]string         `json:"mirrors,omitempty" yaml:"mirrors,omitempty"`
	Configs map[string]RegistryAuthSpec `json:"configs,omitempty" yaml:"configs,omitempty"`
}

// RegistryAuthSpec 配置单个镜像仓库端点。
type RegistryAuthSpec struct {
	CAFile             string `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify,omitzero" yaml:"insecureSkipVerify,omitempty"`
	Username           string `json:"username,omitempty" yaml:"username,omitempty"`
	Password           string `json:"password,omitempty" yaml:"password,omitempty"`
}

// KubeletSpec 配置 kubelet。
type KubeletSpec struct {
	// RootDir 是 kubelet 数据目录（--root-dir）。
	RootDir string `json:"rootDir,omitempty" yaml:"rootDir,omitempty"`
	// ConfigPatch 覆盖 kubelet 配置文件里的字段。
	ConfigPatch map[string]any `json:"configPatch,omitempty" yaml:"configPatch,omitempty"`
	// ExtraArgs 透传 kubelet CLI flag。
	ExtraArgs map[string]string `json:"extraArgs,omitempty" yaml:"extraArgs,omitempty"`
}
