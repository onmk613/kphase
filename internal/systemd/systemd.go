package systemd

import (
	"context"
	"fmt"
	"strings"

	"github.com/onmk613/kphase/internal/execx"
)

// Runner 执行 systemctl；与 execx.Runner 相同，便于直接复用。
type Runner = execx.Runner

// Action 对 unit 执行 start|stop|restart|enable|disable 等动作。
func Action(ctx context.Context, r Runner, unit, action string) error {
	if unit == "" {
		return fmt.Errorf("unit name is empty")
	}
	out, err := r.Run(ctx, "systemctl", action, unit)
	if err != nil {
		return fmt.Errorf("systemctl %s %s failed: %w (output: %s)", action, unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// DaemonReload 重新读取 unit 文件。
func DaemonReload(ctx context.Context, r Runner) error {
	out, err := r.Run(ctx, "systemctl", "daemon-reload")
	if err != nil {
		return fmt.Errorf("systemctl daemon-reload failed: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// IsActive 报告 unit 是否处于 active。
func IsActive(ctx context.Context, r Runner, unit string) (bool, error) {
	out, err := r.Run(ctx, "systemctl", "is-active", unit)
	return parseActive(out, err)
}

// IsEnabled 报告 unit 是否已设置开机自启。
// `systemctl is-enabled` 对未 enable 的 unit 返回非零退出码，这不是错误：
// 只有输出无法识别时才当作真正的错误。
func IsEnabled(ctx context.Context, r Runner, unit string) (bool, error) {
	out, err := r.Run(ctx, "systemctl", "is-enabled", unit)
	return parseEnabled(out, err)
}

// parseEnabled 解析 systemctl is-enabled 的输出。
// enabled/enabled-runtime/static/indirect/alias 都表示"重启后会被拉起"：
// static 的 unit 没有 [Install] 段，但由别的 unit 依赖；kphase 托管的
// unit 都显式 enable，因此这里宁可把 static 视为已启用，避免误报漂移。
// not-found 表示 unit 尚不存在（例如关闭 kubeVip 后还没安装过 kube-vip），
// 它和 disabled 一样属于"未启用"，不是 systemd 查询失败。
func parseEnabled(out []byte, err error) (bool, error) {
	switch strings.TrimSpace(string(out)) {
	case "enabled", "enabled-runtime", "static", "indirect", "alias":
		return true, nil
	case "disabled", "masked", "masked-runtime", "linked", "linked-runtime", "bad", "not-found":
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to query whether the unit is enabled: %w", err)
	}
	return false, nil
}

// state 返回 systemctl is-active 的规范化状态；无法识别时返回 "unknown"。
// 与 parseActive 共用同一份状态集合，避免调用方各自维护一套。
func state(out []byte) string {
	value := strings.TrimSpace(string(out))
	switch value {
	case "active", "reloading", "activating",
		"inactive", "failed", "deactivating", "maintenance":
		return value
	}
	return "unknown"
}

// parseActive 解析 systemctl is-active 的输出。
// 对未运行的 unit，systemctl 返回非零退出码，这不是错误；只有拿不到可识别
// 状态时才当作真正的错误。active/reloading 视为运行中。
func parseActive(out []byte, err error) (bool, error) {
	switch value := state(out); value {
	case "active", "reloading":
		return true, nil
	case "inactive", "failed", "activating", "deactivating", "maintenance":
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to query unit state: %w", err)
	}
	return false, nil
}

// Show 读取 systemctl show 的属性表（例如 LoadState / Result / ExecMainStatus /
// NextElapseUSecRealtime）。属性不存在时不会出现在结果里。
func Show(ctx context.Context, r Runner, unit string, props ...string) (map[string]string, error) {
	args := []string{"show", unit, "--no-page"}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	out, err := r.Run(ctx, "systemctl", args...)
	if err != nil {
		return nil, fmt.Errorf("systemctl show %s failed: %w (output: %s)", unit, err, strings.TrimSpace(string(out)))
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || key == "" {
			continue
		}
		values[key] = value
	}
	return values, nil
}
