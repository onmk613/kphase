package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bininstall"
	"github.com/onmk613/kphase/internal/bom"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/render"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/output"
	"runtime"
)

// ComponentContainerd 是 containerd 在 BOM、渲染结果与备份中的组件名。
const ComponentContainerd = "containerd"

// worker.runtime 默认值：kphase 托管的 containerd。
const (
	// DefaultCRISocket 是 kphase 托管 containerd 的 CRI socket。
	DefaultCRISocket = "unix:///run/containerd/containerd.sock"
	// DefaultServiceName 是 kphase 托管 containerd 的 systemd unit 名。
	DefaultServiceName = "containerd"
	// DefaultUnitName 是 containerd 的 systemd unit 文件名。
	DefaultUnitName = DefaultServiceName + ".service"
	// UnitPath 是 containerd 的 systemd unit 路径。
	UnitPath = "/etc/systemd/system/" + DefaultUnitName
)

// ErrCommandNotFound 表示可执行文件不存在。它就是 os/exec 的 ErrNotFound：
// execx 用 %w 包装命令错误，errors.Is 能穿透到这个哨兵，Status 依据它给出
// “ctr 未安装”这类可操作的提示。
var ErrCommandNotFound = exec.ErrNotFound

// CommandRunner 执行外部命令；ctr 等都经过它。实现统一走 internal/execx
// （linux 用 os/exec 并把合并输出带进错误，其他平台明确拒绝），
// 本包不再维护第二份 exec + stub。
type CommandRunner = execx.Runner

// ServiceManager 是 systemctl 原语；实现与声明都来自 internal/systemd。
type ServiceManager = systemd.Actioner

// Status 是运行时的可观测状态。
type Status struct {
	// Running 表示 unit 处于 active。
	Running bool
	// ConfigHash 是磁盘上受管配置（config.toml + certs.d）的摘要。
	ConfigHash string
	// Message 是给操作者看的一句话状态。
	Message string
}

// Provider 是容器运行时的管理接口。
type Provider interface {
	// Name 返回运行时类型。
	Name() string
	// Install 安装运行时所需的二进制与 unit（幂等）。
	Install(ctx context.Context) error
	// ApplyConfig 应用渲染结果并返回重启/热加载判定。
	ApplyConfig(ctx context.Context, spec *render.Spec) (*Plan, error)
	// Status 返回运行时状态；containerd 托管时用 ctr 确认 API 可用。
	Status(ctx context.Context) (Status, error)
	// MissingImages 返回 refs 中在 containerd 的 k8s.io namespace 里不存在的
	// 镜像引用。查询失败返回 error；调用方必须把它当作未收敛，不能跳过导入。
	MissingImages(ctx context.Context, refs []string) ([]string, error)
}

// InstallReporter 是 Provider 的可选扩展：报告最近一次 Install 是否改写了运行时的
// 二进制或 unit。改写了就必须重启运行时——即使配置没变，正在跑的进程仍是旧文件；
// phase 用类型断言探测。
type InstallReporter interface {
	InstallRewroteRuntime() bool
}

// Options 是 Provider 的全部依赖与开关。
type Options struct {
	// Paths 解析所有目标路径（可指向临时目录）。
	Paths constants.Paths
	// BOM 提供运行时组件的版本（用于缺失检查与日志）。
	BOM *bom.BOM
	// Release 是当前 kphase 版本，仅用于展示。
	Release string
	// MaterialKey 是物料身份 key（见 internal/material），用于定位物料目录；
	// 为空时退回 Release（兼容旧调用方）。
	MaterialKey string
	// InstallDir 是运行二进制的安装目录，空值取 /usr/local/bin。
	InstallDir string
	// Report 接收进度消息。
	Report output.Reporter
	// Commands 执行外部命令；nil 使用当前平台的默认实现。
	Commands CommandRunner
	// Services 执行 systemd 动作；nil 使用当前平台的默认实现。
	Services ServiceManager
	// Now 返回当前时间（可注入）。
	Now func() time.Time
}

// withDefaults 返回补齐默认值后的副本。
func (o Options) withDefaults() Options {
	if o.InstallDir == "" {
		o.InstallDir = o.Paths.LocalBin()
	}
	if o.Report == nil {
		o.Report = output.Discard()
	}
	if o.Commands == nil {
		o.Commands = execx.Default()
	}
	if o.Services == nil {
		o.Services = systemd.DefaultManager()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// 默认值只在 withDefaults 一处填充（NewProvider 已走它）；下面的访问器直读
// 字段，避免两边各自维护回退导致默认值漂移。

func (o Options) reporter() output.Reporter { return o.Report }

func (o Options) commands() CommandRunner { return o.Commands }

func (o Options) services() ServiceManager { return o.Services }

func (o Options) now() time.Time { return o.Now() }

func (o Options) installDir() string {
	if o.InstallDir != "" {
		return o.InstallDir
	}
	return o.Paths.LocalBin()
}

// artifactDir 返回本次 release 的物料目录。
func (o Options) artifactDir() string {
	return artifact.ResolveMaterialDir(o.Paths.Artifacts(), o.material(), runtime.GOOS, runtime.GOARCH)
}

// material 返回物料目录名；未设置 MaterialKey 时退回 Release。
func (o Options) material() string {
	if o.MaterialKey != "" {
		return o.MaterialKey
	}
	return o.Release
}

// DefaultServiceManager 返回当前平台的默认服务管理器（linux 上是 systemd）。
func DefaultServiceManager() ServiceManager { return systemd.DefaultManager() }

// NewProvider 构造托管 containerd 的 provider。
func NewProvider(cfg clusterconfig.RuntimeSpec, opts Options) Provider {
	return &containerdProvider{cfg: cfg, opts: opts.withDefaults()}
}

// Binary 描述一个需要安装到 /usr/local/bin 的可执行文件。
type Binary struct {
	// Name 是可执行文件名，例如 containerd。
	Name string
	// Component 是 BOM 组件名，例如 containerd、runc、ctr。
	Component string
	// Category 是 BOM 类别，同时是物料目录 bin/<category>/… 的一级。
	Category string
	// Version 是该组件的 BOM 版本（用于缺失检查与日志，不决定目录）。
	Version string
	// Required 表示缺失时运行时不完整（Check 会判定为未就绪）。
	Required bool
}

// Binaries 返回运行时二进制；CNI 插件由 installCNIPlugins 单独安装。
func Binaries(b *bom.BOM) []Binary {
	version := func(name string) string {
		if b == nil {
			return ""
		}
		return b.ComponentVersion(name)
	}
	return []Binary{
		{Name: "containerd", Component: ComponentContainerd, Category: bom.CategoryRuntime, Version: version(ComponentContainerd), Required: true},
		{Name: "containerd-shim-runc-v2", Component: ComponentContainerd, Category: bom.CategoryRuntime, Version: version(ComponentContainerd), Required: true},
		{Name: "runc", Component: "runc", Category: bom.CategoryRuntime, Version: version("runc"), Required: true},
		// ctr 是 containerd 自带的客户端，默认随 containerd 安装。
		{Name: "ctr", Component: ComponentContainerd, Category: bom.CategoryRuntime, Version: version(ComponentContainerd), Required: true},
	}
}

// CNIPlugins 返回 BOM 声明的 CNI 插件名。
func CNIPlugins(b *bom.BOM) []string {
	if b == nil {
		return nil
	}
	c, ok := b.Components["cni-plugins"]
	if !ok {
		return nil
	}
	return append([]string(nil), c.Binaries...)
}

// LinkPath 返回 Binary 在安装目录中的实际路径。
func LinkPath(installDir, name string) string {
	if installDir == "" {
		installDir = constants.DefaultLocalBinDir
	}
	return filepath.Join(installDir, name)
}

// MissingBinaries 返回缺失的必需二进制。
func MissingBinaries(paths constants.Paths, installDir string, bins []Binary) []string {
	if installDir == "" {
		installDir = paths.LocalBin()
	}
	var out []string
	for _, b := range bins {
		if !b.Required {
			continue
		}
		if checkBinary(installDir, b) != nil {
			out = append(out, b.Name)
		}
	}
	return out
}

// MissingCNIPlugins 返回 /opt/cni/bin 中缺失或不可执行的插件。
// 判据与 checkBinary 一致：Lstat（不跟随软链）、普通文件、任一执行位；
// 软链指向的插件在 containerd 的 MountNamespace 里可能失效，不算已安装。
func MissingCNIPlugins(paths constants.Paths, b *bom.BOM) []string {
	names := CNIPlugins(b)
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !isExecutableFile(filepath.Join(paths.CNIBin(), name)) {
			out = append(out, name)
		}
	}
	return out
}

// InstalledBinaryDrift 返回已安装的运行时/CNI 二进制与当前 release 物料
// 不一致的名字（含权限漂移）。locateBinary 会按 meta 的 sha256 校验物料
// 来源本身；这里再比较安装目录里的实际文件，堵住“同 release 重新导入物料
// 后 Check 只看文件存在便跳过安装”的假阳性。没有 meta 的物料也会比较
// 实际内容；物料缺失时把名字作为漂移返回，让 Check 进入会报清晰错误的安装。
func InstalledBinaryDrift(paths constants.Paths, installDir string, b *bom.BOM, materialKey string) []string {
	if b == nil || materialKey == "" {
		return nil
	}
	root := artifact.ResolveMaterialDir(paths.Artifacts(), materialKey, runtime.GOOS, runtime.GOARCH)
	var out []string
	for _, bin := range Binaries(b) {
		src, err := locateBinary(root, bin)
		if err != nil {
			out = append(out, bin.Name)
			continue
		}
		if !bininstall.Matches(src.Path, LinkPath(installDir, bin.Name)) {
			out = append(out, bin.Name)
		}
	}
	for _, name := range CNIPlugins(b) {
		src, err := locateBinary(root, Binary{
			Name: name, Component: "cni-plugins", Category: bom.CategoryCNI,
			Version: b.ComponentVersion("cni-plugins"),
		})
		if err != nil {
			out = append(out, name)
			continue
		}
		if !bininstall.Matches(src.Path, filepath.Join(paths.CNIBin(), name)) {
			out = append(out, name)
		}
	}
	return out
}

// isExecutableFile 报告 path 是否是带执行位的普通文件（不接受软链与目录）。
func isExecutableFile(target string) bool {
	info, err := os.Lstat(target)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// checkBinary 校验安装目录中的可执行文件。
func checkBinary(installDir string, b Binary) error {
	target := LinkPath(installDir, b.Name)
	if _, err := os.Lstat(target); err != nil {
		return fmt.Errorf("%s is not installed: %w", b.Name, err)
	}
	if !isExecutableFile(target) {
		return fmt.Errorf("%s is not a regular executable file (%s)", b.Name, target)
	}
	return nil
}
