package render

import (
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/profile"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// BuilderFunc 把函数适配成 Builder 接口。
type BuilderFunc struct {
	N         string
	AppliesFn func(*Context) bool
	RenderFn  func(*Context, *Spec) error
}

// Name 实现 Builder。
func (b BuilderFunc) Name() string { return b.N }

// Applies 实现 Builder。
func (b BuilderFunc) Applies(c *Context) bool {
	if b.AppliesFn == nil {
		return true
	}
	return b.AppliesFn(c)
}

// Render 实现 Builder。
func (b BuilderFunc) Render(c *Context, spec *Spec) error { return b.RenderFn(c, spec) }

// DefaultBuilders 按依赖顺序返回节点的组件 builder。
// 顺序即依赖：runtime → etcd → 控制面 → kubelet。每个 builder 自己判断是否适用，
// 因此同一份代码可以渲染 master、worker 和 etcd 节点。
func DefaultBuilders() []Builder {
	return []Builder{
		BuilderFunc{N: "runtime", AppliesFn: func(c *Context) bool {
			return c.Host != nil && c.Host.IsWorker()
		}, RenderFn: renderRuntime},
		BuilderFunc{N: "control-plane", AppliesFn: func(c *Context) bool { return c.IsMaster() }, RenderFn: renderControlPlane},
		// etcd 以 systemd unit 运行，由 etcd-member builder 渲染：
		// stacked 形态是 master 上的 etcd.service；external 由用户管理，不渲染。
		BuilderFunc{N: "etcd-member", AppliesFn: RunsEtcd, RenderFn: renderEtcdMemberBuilder},
		// kubelet 运行在所有注册为 Node 的主机上（master 与 worker，）。
		BuilderFunc{N: "kubelet", AppliesFn: func(c *Context) bool {
			// 纯控制面 master 没有 kubelet；只有 worker（含 [master, worker]）
			// 才注册为 Node。
			return c.Host != nil && c.Host.IsWorker()
		}, RenderFn: renderKubeletBuilder},
	}
}

// renderEtcdMemberBuilder 渲染本机 stacked etcd 成员的 etcd.service。
func renderEtcdMemberBuilder(c *Context, spec *Spec) error {
	p, err := LoadProfile(c)
	if err != nil {
		return err
	}
	data, err := EtcdFlags(c)
	if err != nil {
		return err
	}
	data.Binary = "/usr/local/bin/etcd"
	data.ExtraArgs = ComponentExtraArgs(c, constants.ComponentEtcd)
	flags, err := p.RenderFlags(constants.ComponentEtcd, data)
	if err != nil {
		return err
	}
	unit := SystemdUnit{
		Name:             "etcd.service",
		Description:      "kphase managed etcd (stacked member)",
		ExecStart:        strings.Join(flags, " "),
		Restart:          "always",
		RestartSec:       "5",
		RuntimeDirectory: "etcd",
		Wants:            []string{"network-online.target"},
		After:            []string{"network-online.target"},
	}
	spec.AddFile(
		c.Paths.Resolve("/etc/systemd/system/"+unit.Name),
		[]byte(unit.Render()),
		0o644,
		constants.ComponentEtcd,
		KindUnit,
		ActionRestart,
	)
	return nil
}

// renderKubeletBuilder 渲染 kubelet 配置与 systemd unit。
func renderKubeletBuilder(c *Context, spec *Spec) error {
	data, err := KubeletFlags(c)
	if err != nil {
		return err
	}
	data.ExtraArgs = ComponentExtraArgs(c, constants.ComponentKubelet)
	return renderKubelet(c, spec, data)
}

// renderKubelet 渲染 kubelet 配置与 systemd unit。
func renderKubelet(c *Context, spec *Spec, data *profile.KubeletFlags) error {
	p, err := LoadProfile(c)
	if err != nil {
		return err
	}
	rendered, err := p.RenderConfig(constants.ComponentKubelet, data)
	if err != nil {
		return err
	}
	if len(c.Cluster.Node.Kubelet.ConfigPatch) > 0 {
		rendered, err = MergeConfigPatch(rendered, c.Cluster.Node.Kubelet.ConfigPatch)
		if err != nil {
			return fmt.Errorf("failed to merge kubelet.configPatch: %w", err)
		}
	}
	content := fsutil.EnsureTrailingNewline([]byte(rendered))
	spec.AddFile(
		c.Paths.KubeletConfig(),
		content,
		0o644,
		constants.ComponentKubelet,
		KindConfig,
		// 修改 kubelet 配置必须重启 kubelet。
		ActionRestart,
	)
	flags, err := p.RenderFlags(constants.ComponentKubelet, data)
	if err != nil {
		return err
	}
	unit := SystemdUnit{
		Name:        constants.ComponentKubelet + ".service",
		Description: "kphase managed kubelet",
		ExecStart:   "/usr/local/bin/kubelet " + strings.Join(flags[1:], " "),
		Wants:       []string{"network-online.target"},
		// kubelet 必须在容器运行时之后启动；自定义 CRI 时 containerd.service 不存在，
		// systemd 会忽略对不存在 unit 的排序，因此无需按运行时类型分叉。
		After:   []string{"network-online.target", "containerd.service"},
		Restart: "always",
		// kubelet 由 systemd 守护，崩溃即重启。
		RuntimeDirectory: "kubelet",
	}
	spec.AddFile(
		c.Paths.Resolve("/etc/systemd/system/"+unit.Name),
		[]byte(unit.Render()),
		0o644,
		constants.ComponentKubelet,
		KindUnit,
		ActionRestart,
	)
	return nil
}

// renderRuntime 渲染 containerd 的 config.toml 与 registry certs.d 目录树。
func renderRuntime(c *Context, spec *Spec) error {
	rendered, err := RenderContainerdConfig(c)
	if err != nil {
		return err
	}
	spec.AddFile(
		ContainerdConfigPathAt(c.Paths),
		rendered,
		0o644,
		"containerd",
		KindConf,
		// certs.d / config.toml 的变更需要重启 containerd。
		ActionRestart,
	)
	for path, content := range RenderRegistryHosts(c) {
		// hosts.toml 可能含 registry 的 Basic 凭据（authorization 头），
		// 因此固定 0600 并标记 Secret：--diff 只报状态，不打印内容。
		spec.Add(File{
			Path: path, Content: content, Mode: 0o600,
			Component: "containerd", Kind: KindConf, OnChange: ActionNone, Secret: true,
		})
	}
	return nil
}

// SystemdUnit 是一个最小化的 systemd unit 渲染器。
// 放在渲染包里，保证 binary 模式的单元文件与静态 Pod 清单使用同一份 FlagsData。
type SystemdUnit struct {
	Name             string
	Description      string
	ExecStart        string
	Wants            []string
	After            []string
	Restart          string
	RestartSec       string
	RuntimeDirectory string
	// Extra 原样追加（已是格式化好的 systemd 指令）。
	Extra []string
	// Type 是 [Service] Type；空值用 simple。containerd 用 notify：它就绪后会
	// sd_notify，systemctl start/restart 因此只在真正开始服务后返回。
	Type string
}

// execStartEscaper 把一个 argv 元素转义成 systemd ExecStart 的双引号字面量。
//
// 为什么必须转义：systemd 解析 ExecStart 时会对未加引号的 token 做两类展开，
// 任何一类都会悄悄改变参数值或让整个 unit 加载失败——
//   - `$VAR` / `${VAR}` 是环境变量展开：值里出现 "$"（例如 kube-proxy 风格的
//     "$(NODE_NAME)"、extraArgs 里带的密码）会被替换成服务进程的环境，变成空串
//     或完全不同的东西；systemd 用 "$$" 表示字面量 "$"。
//   - `%n`、`%i`、`%H` 等是 unit 说明符（specifier）：会被展开成 unit 名、主机名等；
//     落单的 "%" 则让 systemd 报 "Invalid escape sequence"，unit 直接加载失败。
//     systemd 用 "%%" 表示字面量 "%"。
//
// 另外 systemd 只认双引号，单引号不是 quoting 字符：一个落单的 "'" 会让 unit
// 解析失败，所以不能靠单引号"包裹"参数。
//
// 做法是给每个 token 都套上双引号，并在套引号前转义反斜杠、双引号、"$"、"%"。
// systemd 对带引号的 token 会去引号并处理转义，组件拿到的 argv 与渲染时的值
// 逐字节一致。第一个 token（二进制路径）同样处理：路径里出现 "$"/"%" 的可能
// 性很小，但统一处理比留一个例外更安全。
var execStartEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "$$", "%", "%%")

// quoteExecArg 输出 systemd ExecStart 里一个带双引号的参数字面量（见 execStartEscaper）。
func quoteExecArg(arg string) string {
	return `"` + execStartEscaper.Replace(arg) + `"`
}

// renderExecStart 把单行 argv 渲染成 systemd 反斜杠续行的多行 ExecStart。
// 参数值不允许含空白（profile.validateFlagValue），因此按空白切分不会拆坏参数；
// 续行缩进只为人读，systemd 合并后仍按空白切分 argv。最后一个参数不带反斜杠。
// 每个 token（含 argv[0]）都经 quoteExecArg 转义并加双引号，防止 "$VAR" 展开、
// "%n" 说明符与落单的单引号改变参数值或让 unit 加载失败。
func renderExecStart(execStart string) string {
	args := strings.Fields(execStart)
	if len(args) == 0 {
		return "ExecStart=\n"
	}
	var b strings.Builder
	for i, arg := range args {
		if i == 0 {
			b.WriteString("ExecStart=")
		} else {
			b.WriteString(" \\\n    ")
		}
		b.WriteString(quoteExecArg(arg))
	}
	b.WriteString("\n")
	return b.String()
}

// Render 返回 unit 文件内容。
func (u SystemdUnit) Render() string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", u.Description)
	for _, w := range u.Wants {
		fmt.Fprintf(&b, "Wants=%s\n", w)
	}
	for _, a := range u.After {
		fmt.Fprintf(&b, "After=%s\n", a)
	}
	b.WriteString("\n[Service]\n")
	if u.Type == "" {
		u.Type = "simple"
	}
	fmt.Fprintf(&b, "Type=%s\n", u.Type)
	b.WriteString(renderExecStart(u.ExecStart))
	if u.Restart == "" {
		u.Restart = "always"
	}
	fmt.Fprintf(&b, "Restart=%s\n", u.Restart)
	if u.RestartSec == "" {
		u.RestartSec = "5"
	}
	fmt.Fprintf(&b, "RestartSec=%s\n", u.RestartSec)
	if u.RuntimeDirectory != "" {
		fmt.Fprintf(&b, "RuntimeDirectory=%s\n", u.RuntimeDirectory)
	}
	b.WriteString("LimitNOFILE=1048576\nLimitNPROC=infinity\nLimitCORE=infinity\n")
	b.WriteString("TasksMax=infinity\n")
	for _, extra := range u.Extra {
		b.WriteString(extra)
		b.WriteString("\n")
	}
	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}
