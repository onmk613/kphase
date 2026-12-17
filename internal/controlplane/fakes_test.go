package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/constants"
)

// fakeSystemd 记录 systemctl 调用；active 决定 IsActive 的答案，
// restart/start 会把它置为 true（模拟服务真的起来）。
type fakeSystemd struct {
	calls    []string
	failOn   string
	reloaded int
	active   bool
}

func (f *fakeSystemd) DaemonReload(context.Context) error {
	f.reloaded++
	f.calls = append(f.calls, "daemon-reload")
	return nil
}

func (f *fakeSystemd) Action(_ context.Context, unit, action string) error {
	f.calls = append(f.calls, action+" "+unit)
	if f.failOn == action+" "+unit {
		return errors.New("systemd 拒绝")
	}
	switch action {
	case "start", "restart":
		f.active = true
	case "stop":
		f.active = false
	}
	return nil
}

func (f *fakeSystemd) IsActive(context.Context, string) (bool, error) { return f.active, nil }

// unitTarget 返回组件 unit 在测试根下的路径（BinaryRunner.UnitPath 已删除）。
func unitTarget(paths constants.Paths, component Component) string {
	return paths.Resolve("/etc/systemd/system/" + string(component) + ".service")
}

// fakeHealth 是可控的健康检查器。
type fakeHealth struct{ err error }

// Check 实现 HealthChecker。
func (f *fakeHealth) Check(context.Context, HealthCheck) error { return f.err }

func unitFor(component Component) []byte {
	return []byte("[Unit]\nDescription=kphase managed " + string(component) + "\n\n[Service]\nExecStart=/usr/local/bin/" + string(component) + "\nRestart=always\n")
}

func binaryRunner(t *testing.T, sys *fakeSystemd, health HealthChecker) (*BinaryRunner, constants.Paths) {
	t.Helper()
	paths := constants.Paths{Root: t.TempDir()}
	opts := Options{
		Paths:        paths,
		Health:       health,
		Timeout:      40 * time.Millisecond,
		PollInterval: time.Millisecond,
		Sleep:        func(time.Duration) {},
	}
	return NewBinaryRunner(opts, sys), paths
}
