package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/systemd"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// ServiceManager 驱动控制面组件的 systemd；
// 与 runtime/etcd 共用 internal/systemd.Actioner。
type ServiceManager = systemd.Actioner

// BinaryRunner 把控制面组件作为 systemd unit 应用。
type BinaryRunner struct {
	opts    Options
	Service ServiceManager
}

// NewBinaryRunner 返回 systemd runner。
func NewBinaryRunner(opts Options, service ServiceManager) *BinaryRunner {
	opts.Defaults()
	return &BinaryRunner{opts: opts, Service: service}
}

// unitPath 返回组件的 systemd unit 路径。
func (r *BinaryRunner) unitPath(component Component) string {
	return r.opts.Paths.Resolve("/etc/systemd/system/" + string(component) + ".service")
}

// Apply 实现 Runner。
//
// 重启判据：unit 内容真的变了，或调用方通过 RenderedSpec.Restart 要求重启
// （release 变化换了二进制、上一次写 unit 后重启失败）。内容未变且服务在运行时
// 只保证 enable，不再 restart——否则每次 install 的幂等重跑都会无故打断
// apiserver。启动/重启失败时回滚到上一个 unit。
func (r *BinaryRunner) Apply(ctx context.Context, spec *RenderedSpec) error {
	if spec == nil {
		return fmt.Errorf("binary: rendered output is empty")
	}
	if len(spec.Unit) == 0 {
		return fmt.Errorf("binary: %s has no unit content (control plane components must render a systemd unit)", spec.Component)
	}
	unit := unitName(spec.Component)
	target := r.unitPath(spec.Component)
	previous, hadPrevious := readFileIfExists(target)

	changed, err := fsutil.WriteFileIfChanged(target, spec.Unit, 0o644)
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", target, err)
	}
	if changed {
		r.opts.Report("wrote %s", target)
	} else {
		r.opts.Report("%s already has the desired content; skipping write", target)
	}
	if err := r.reload(ctx); err != nil {
		return err
	}
	if err := r.Service.Action(ctx, unit, "enable"); err != nil {
		return err
	}
	if changed || spec.Restart {
		if err := r.Service.Action(ctx, unit, "restart"); err != nil {
			return r.rollbackUnit(ctx, target, previous, hadPrevious, fmt.Errorf("failed to restart %s: %w", spec.Component, err))
		}
	} else {
		active, activeErr := r.Service.IsActive(ctx, unit)
		if activeErr != nil {
			r.opts.Report("cannot determine whether %s is running (%v); treating it as not running", unit, activeErr)
		}
		if activeErr == nil && active {
			r.opts.Report("%s is already running and its unit is unchanged; not restarting", unit)
		} else if err := r.Service.Action(ctx, unit, "start"); err != nil {
			return r.rollbackUnit(ctx, target, previous, hadPrevious, fmt.Errorf("failed to start %s: %w", spec.Component, err))
		}
	}
	if err := waitHealthy(ctx, r.opts, spec.Component, defaultHealth(spec.Component, r.opts.APIServerPort)); err != nil {
		return r.rollbackUnit(ctx, target, previous, hadPrevious, err)
	}
	return nil
}

// rollbackUnit 恢复上一个 unit（或删除全新的 unit）并重启组件，
// 这样重启失败不会留下一个坏掉的 unit。
func (r *BinaryRunner) rollbackUnit(ctx context.Context, target string, previous []byte, hadPrevious bool, cause error) error {
	if hadPrevious {
		if _, err := fsutil.WriteFileIfChanged(target, previous, 0o644); err != nil {
			return fmt.Errorf("%w; rolling back the unit also failed: %v", cause, err)
		}
	} else if err := fsutil.RemoveIfExists(target); err != nil {
		return fmt.Errorf("%w; removing the new unit also failed: %v", cause, err)
	}
	if err := r.reload(ctx); err != nil {
		return fmt.Errorf("%w; daemon-reload failed: %v", cause, err)
	}
	if hadPrevious {
		if err := r.Service.Action(ctx, unitName(componentOf(target)), "restart"); err != nil {
			return fmt.Errorf("%w; restart after rollback failed: %v", cause, err)
		}
	}
	return fmt.Errorf("%w (unit rolled back)", cause)
}

// reload 执行 daemon-reload；缺少 systemd 时会给出明确报错。
func (r *BinaryRunner) reload(ctx context.Context) error {
	if r.Service == nil {
		return fmt.Errorf("binary: ServiceManager not provided (control plane components require systemd)")
	}
	if err := r.Service.DaemonReload(ctx); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed: %w", err)
	}
	return nil
}

// Restart 实现 Runner。
func (r *BinaryRunner) Restart(ctx context.Context, component Component) error {
	if err := r.Service.Action(ctx, unitName(component), "restart"); err != nil {
		return err
	}
	r.opts.Report("restarted %s", component)
	return waitHealthy(ctx, r.opts, component, defaultHealth(component, r.opts.APIServerPort))
}

// IsEnabled 报告组件 unit 是否开机自启。
// Service 不是 systemd.Manager（例如自定义实现）时返回 true：不把“无法查询”
// 当成“未启用”，否则自定义实现会被误判为漂移。
func (r *BinaryRunner) IsEnabled(ctx context.Context, component Component) (bool, error) {
	if ec, ok := r.Service.(systemd.EnabledChecker); ok {
		return ec.IsEnabled(ctx, unitName(component))
	}
	return true, nil
}

// Health 实现 Runner。
func (r *BinaryRunner) Health(ctx context.Context, component Component) error {
	if r.opts.Health == nil {
		return nil
	}
	return r.opts.Health.Check(ctx, defaultHealth(component, r.opts.APIServerPort))
}

func unitName(component Component) string { return string(component) + ".service" }

// readFileIfExists 读取文件；不存在时返回 false，而不是错误。
func readFileIfExists(path string) ([]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return data, true
}

// componentOf 从 unit 路径还原组件名。
func componentOf(unitPath string) Component {
	base := filepath.Base(unitPath)
	return Component(strings.TrimSuffix(base, ".service"))
}

// SystemdRunnerOptions 是生产环境构造控制面 Runner 的全部参数：
// 路径、健康探针、apiserver 端口与 systemd 超时。
type SystemdRunnerOptions struct {
	// Paths 解析所有目标路径。
	Paths constants.Paths
	// APIServerPort 是 kube-apiserver 的监听端口；<=0 使用默认 6443。
	APIServerPort int
	// Report 接收进度消息（通常是 phase 的 Debugf）。
	Report func(format string, args ...any)
}

// NewSystemdRunner 返回基于 systemd 的生产 Runner。
// control-plane phase 与 certs phase 共用这一份构造，避免两处各自拼
// Options 与 Manager 超时。
func NewSystemdRunner(opts SystemdRunnerOptions) (Runner, error) {
	return NewRunner(Options{
		Paths:         opts.Paths,
		Health:        NewHTTPChecker(),
		APIServerPort: opts.APIServerPort,
		Report:        opts.Report,
	}, systemd.Manager{Timeout: 30 * time.Second})
}

// NewRunner 返回 systemd runner。
func NewRunner(opts Options, service ServiceManager) (Runner, error) {
	if service == nil {
		return nil, fmt.Errorf("binary: ServiceManager (systemd) is required")
	}
	return NewBinaryRunner(opts, service), nil
}
