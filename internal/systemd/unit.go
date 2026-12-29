package systemd

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/onmk613/kphase/internal/execx"
	"github.com/onmk613/kphase/internal/util/output"
)

var (
	// quotedExecArgEscaper 用于必须保留空白（避免拆成多个 argv）的带引号参数。
	// 双引号内单引号没有特殊含义；% 与 $ 仍要写成 %% 与 $$。
	quotedExecArgEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "$$", "%", "%%")
	// unquotedExecArgEscaper 用于无空白参数：单引号也会被 systemd 当作 quoting
	// 字符，因此必须与双引号、反斜杠一起转义。
	unquotedExecArgEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "'", "\\'", "$", "$$", "%", "%%")
)

// ExecArg 按 systemd.exec(5) 与 systemd.syntax(7) 的规则渲染 ExecStart 的一个参数。
// 无空白参数不加外层引号，便于直接复制命令行；含空白或为空时保留双引号，
// 否则会被 systemd 按空白拆成多个参数。两类形态都转义 "$"、"%" 与引号/反斜杠。
func ExecArg(arg string) string {
	if arg != "" && !strings.ContainsFunc(arg, unicode.IsSpace) {
		if arg == ";" {
			return `\;`
		}
		return unquotedExecArgEscaper.Replace(arg)
	}
	return `"` + quotedExecArgEscaper.Replace(arg) + `"`
}

// ServiceManager 是 kphase 托管 unit 的最小契约。
// kubelet phase 与 reset/leave 共用这一份实现；显式注入内存实现。
type ServiceManager interface {
	// Enable 让 unit 开机自启（并先 reload systemd）。
	Enable(ctx context.Context, unit string) error
	// Restart 启动 unit，已在运行时重启。
	Restart(ctx context.Context, unit string) error
	// Stop 停止 unit，但不取消开机自启。
	Stop(ctx context.Context, unit string) error
	// IsActive 报告 unit 当前是否处于 active。
	IsActive(ctx context.Context, unit string) (bool, error)
}

// UnitController 以幂等方式操作 systemd unit。
// 每个动作都先读状态：已经运行/已经停止时不重复执行 systemctl，
// 并在日志里明确区分"已停止"和"原本未运行"。
//
// 它自己不包装 systemctl：执行器与超时统一经 Manager，本类型只负责
// 运维语义（DryRun 只报告、Report 输出、nil Runner 拒绝执行）。
type UnitController struct {
	// Runner 执行 systemctl；为 nil 时所有动作都返回错误（与 Manager 不同：
	// 控制器只被显式接线的地方使用，不能悄悄落到本机 systemctl）。
	Runner execx.Runner
	// Report 接收进度消息。
	Report output.Reporter
	// DryRun 只报告计划动作，不执行任何命令。
	DryRun bool
	// Timeout 限制单次 systemctl 动作；0 表示不额外限时。
	Timeout time.Duration
}

// manager 返回共享同一执行器与超时的 Manager；调用方需先确认 Runner 非 nil。
func (u UnitController) manager() Manager { return Manager{Runner: u.Runner, Timeout: u.Timeout} }

func (u UnitController) reporter() output.Reporter {
	if u.Report == nil {
		return output.Discard()
	}
	return u.Report
}

// run 执行一条 systemctl 子命令（nil Runner 时拒绝，而不是落到本机 systemctl）。
func (u UnitController) run(ctx context.Context, args ...string) error {
	if u.Runner == nil {
		return fmt.Errorf("systemd is unavailable: no command runner configured")
	}
	m := u.manager()
	ctx, cancel := m.withTimeout(ctx)
	defer cancel()
	_, err := m.runner().Run(ctx, "systemctl", args...)
	return err
}

// DaemonReload 重新加载 unit 文件，让刚写入的 unit 生效。
func (u UnitController) DaemonReload(ctx context.Context) error {
	if u.Runner == nil {
		return fmt.Errorf("systemd is unavailable: no command runner configured")
	}
	return u.manager().DaemonReload(ctx)
}

// IsActive 报告 unit 是否处于 active。
// `systemctl is-active` 对未运行的 unit 也返回非零退出码，因此先解析输出，
// 只有连状态都拿不到时才认为是真正的错误。
func (u UnitController) IsActive(ctx context.Context, unit string) (bool, error) {
	if u.Runner == nil {
		return false, fmt.Errorf("systemd is unavailable: no command runner configured")
	}
	return u.manager().IsActive(ctx, unit)
}

// IsEnabled 报告 unit 是否开机自启。
func (u UnitController) IsEnabled(ctx context.Context, unit string) (bool, error) {
	if u.Runner == nil {
		return false, fmt.Errorf("systemd is unavailable: no command runner configured")
	}
	return u.manager().IsEnabled(ctx, unit)
}

// Stop 停止 unit（幂等）：原本未运行时只记录，不执行 systemctl stop。
func (u UnitController) Stop(ctx context.Context, unit string) error {
	if u.DryRun {
		u.reporter().Infof("stopping %s (dry-run)", unit)
		return nil
	}
	active, err := u.IsActive(ctx, unit)
	switch {
	case err != nil:
		u.reporter().Warnf("failed to query the state of %s (%v); attempting to stop it anyway", unit, err)
	case !active:
		u.reporter().Infof("%s was not running; skipping stop", unit)
		return nil
	}
	if err := u.run(ctx, "stop", unit); err != nil {
		return fmt.Errorf("failed to stop %s: %w; run systemctl status %s for details", unit, err, unit)
	}
	u.reporter().Infof("stopped %s", unit)
	return nil
}

// Disable 取消开机自启。
// 节点上根本没有这个 unit（例如 worker 没有 etcd）不是失败：用
// `systemctl show -p LoadState` 判断是否为 not-found，而不是匹配 systemctl
// 的英文输出；查询失败则照常执行 disable，让它以真实错误失败。
func (u UnitController) Disable(ctx context.Context, unit string) error {
	if u.DryRun {
		u.reporter().Infof("disabling %s (dry-run)", unit)
		return nil
	}
	if u.Runner != nil {
		props, err := u.manager().Show(ctx, unit, "LoadState")
		if err == nil && props["LoadState"] == "not-found" {
			u.reporter().Infof("%s does not exist; skipping disable", unit)
			return nil
		}
	}
	if err := u.run(ctx, "disable", unit); err != nil {
		return fmt.Errorf("failed to disable %s: %w; run systemctl status %s for details", unit, err, unit)
	}
	u.reporter().Infof("disabled %s", unit)
	return nil
}

// Enable 让 unit 开机自启：先 daemon-reload 再 enable。
func (u UnitController) Enable(ctx context.Context, unit string) error {
	if u.DryRun {
		u.reporter().Infof("enabling %s (dry-run)", unit)
		return nil
	}
	if err := u.DaemonReload(ctx); err != nil {
		return err
	}
	if err := u.run(ctx, "enable", unit); err != nil {
		return fmt.Errorf("failed to enable %s: %w; verify that the unit file was written to /etc/systemd/system, then run systemctl enable %s for details", unit, err, unit)
	}
	u.reporter().Infof("enabled %s (starts on boot)", unit)
	return nil
}

// Restart 启动 unit，已在运行时则重启。
func (u UnitController) Restart(ctx context.Context, unit string) error {
	if u.DryRun {
		u.reporter().Infof("restarting %s (dry-run)", unit)
		return nil
	}
	if err := u.run(ctx, "restart", unit); err != nil {
		return fmt.Errorf("failed to restart %s: %w; run systemctl status %s and journalctl -u %s for details", unit, err, unit, unit)
	}
	u.reporter().Infof("restarted %s", unit)
	return nil
}
