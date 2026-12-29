package controlplane

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/waitx"
)

// Component 标识一个控制面组件。
type Component string

// 控制面组件。
const (
	ComponentEtcd              Component = constants.ComponentEtcd
	ComponentAPIServer         Component = constants.ComponentAPIServer
	ComponentControllerManager Component = constants.ComponentControllerManager
	ComponentScheduler         Component = constants.ComponentScheduler
	ComponentKubelet           Component = constants.ComponentKubelet
)

// RenderedSpec 是一个组件期望的落盘状态。
type RenderedSpec struct {
	// Component 是该 spec 所属的组件。
	Component Component
	// Unit 是 systemd unit 文件内容。
	Unit []byte
	// Restart 为 true 时即使 unit 内容未变也重启组件。两个来源：
	// release 变化（二进制换了、unit 可能没变）与上一次“写 unit 后重启失败”的
	// 待重启标记；由 phase 判定后传入——本包不能依赖 internal/phase。
	Restart bool
}

// HealthCheck 描述一个组件的健康检查端点。
type HealthCheck struct {
	// Scheme 是 http 或 https。
	Scheme string
	// Address 是 host:port。
	Address string
	// Path 是端点路径，例如 /readyz。
	Path string
	// ExpectStatus 列出可接受的 HTTP 状态码；为空表示只接受 200。
	// kcm/scheduler 的 /healthz 在未授权访问时返回 401/403，但进程已经起来了，
	// 因此这两个组件把 401/403 也视为“已就绪”。
	ExpectStatus []int
	// Timeout 是单次请求超时。
	Timeout time.Duration
}

// URL 渲染健康检查 URL。
func (h HealthCheck) URL() string {
	scheme := h.Scheme
	if scheme == "" {
		scheme = "https"
	}
	path := h.Path
	if path == "" {
		path = "/healthz"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return fmt.Sprintf("%s://%s%s", scheme, h.Address, path)
}

// Accepts 表示某个 HTTP 状态码是否算就绪。
func (h HealthCheck) Accepts(status int) bool {
	if len(h.ExpectStatus) == 0 {
		return status == 200
	}
	return slices.Contains(h.ExpectStatus, status)
}

// HealthChecker 执行 HTTP 探活。
type HealthChecker interface {
	// Check 在组件就绪时返回 nil。
	Check(ctx context.Context, h HealthCheck) error
}

// Runner 应用渲染好的控制面 spec。
type Runner interface {
	// Apply 写入组件文件，内容变化（或 RenderedSpec.Restart）时重启，并等待其健康。
	Apply(ctx context.Context, spec *RenderedSpec) error
	// Restart 强制重启并等待其重新健康。
	Restart(ctx context.Context, component Component) error
	// Health 探活一个组件。
	Health(ctx context.Context, component Component) error
}

// Options 是 Runner 的依赖。
type Options struct {
	// Paths 解析所有目标路径。
	Paths constants.Paths
	// Health 执行探活。
	Health HealthChecker
	// Timeout 限制“等待到健康”的时间。
	Timeout time.Duration
	// PollInterval 是健康轮询间隔。
	PollInterval time.Duration
	// Sleep 可注入；nil 用 time.Sleep。
	Sleep func(time.Duration)
	// Report 接收进度消息。
	Report func(format string, args ...any)
	// APIServerPort 是 kube-apiserver 的监听端口；0 表示使用默认 6443。
	APIServerPort int
}

// Defaults 补齐未设置的选项。
func (o *Options) Defaults() {
	if o.Timeout <= 0 {
		o.Timeout = 90 * time.Second
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 2 * time.Second
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Report == nil {
		o.Report = func(string, ...any) {}
	}
	if o.APIServerPort <= 0 {
		o.APIServerPort = constants.APIServerPort
	}
}

// CommandRunner 执行主机命令（systemctl / ctr）。
type CommandRunner = execx.Runner

// waitHealthy 轮询健康端点，直到就绪或超时。
// 唯一的等待实现在 internal/util/waitx；这里只负责把最后一次探测错误与
// 组件名拼成面向运维的文案。
func waitHealthy(ctx context.Context, opts Options, component Component, h HealthCheck) error {
	if opts.Health == nil || h.Address == "" {
		// 没有定义健康端点的组件（例如 kube-vip）只确认 systemd restart 成功，
		// 不能拿空地址拼出无效 URL 后一直等到超时。
		return nil
	}
	var lastErr error
	err := waitx.Poll(ctx, waitx.Options{Timeout: opts.Timeout, Interval: opts.PollInterval, Sleep: opts.Sleep}, func() (bool, error) {
		lastErr = opts.Health.Check(ctx, h)
		return lastErr == nil, lastErr
	})
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("%s did not become ready within %s: %w", component, opts.Timeout, lastErr)
}

// defaultHealth 返回组件文档中记录的健康端点。
// etcd 虽然由 etcd phase 以 etcd.service 管理，但证书重签后 certs phase
// （internal/phase/certs）会用本包的 Runner.Restart 重启它并等待健康，
// 因此这里必须保留 etcd 的探针。
func defaultHealth(c Component, apiServerPort int) HealthCheck {
	if apiServerPort <= 0 {
		apiServerPort = constants.APIServerPort
	}
	switch c {
	case ComponentAPIServer:
		return HealthCheck{Scheme: "https", Address: fmt.Sprintf("127.0.0.1:%d", apiServerPort), Path: "/readyz"}
	case ComponentControllerManager:
		return HealthCheck{
			Scheme: "https", Address: fmt.Sprintf("127.0.0.1:%d", constants.ControllerManagerPort), Path: "/healthz",
			// 未授权访问返回 401/403 时进程已经可用。
			ExpectStatus: []int{200, 401, 403},
		}
	case ComponentScheduler:
		return HealthCheck{
			Scheme: "https", Address: fmt.Sprintf("127.0.0.1:%d", constants.SchedulerPort), Path: "/healthz",
			ExpectStatus: []int{200, 401, 403},
		}
	case ComponentEtcd:
		return HealthCheck{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", constants.EtcdMetricsPort), Path: "/health"}
	case ComponentKubelet:
		return HealthCheck{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", constants.KubeletHealthzPort), Path: "/healthz"}
	default:
		return HealthCheck{}
	}
}

// ComponentHealth 返回组件的健康探针；apiserver 使用给定端口，
// apiServerPort<=0 时回退到默认端口。
func ComponentHealth(c Component, apiServerPort int) HealthCheck {
	return defaultHealth(c, apiServerPort)
}
