package controlplane

import (
	"context"
	"errors"
	"os"
	"strings"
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

func TestBinaryApplyWritesUnitAndStartsService(t *testing.T) {
	sys := &fakeSystemd{}
	r, paths := binaryRunner(t, sys, &fakeHealth{})
	spec := &RenderedSpec{Component: ComponentAPIServer, Unit: unitFor(ComponentAPIServer)}
	if err := r.Apply(context.Background(), spec); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	target := unitTarget(paths, ComponentAPIServer)
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("unit 未写入: %v", err)
	}
	if !strings.Contains(string(data), "ExecStart=/usr/local/bin/kube-apiserver") {
		t.Fatalf("unit 内容不正确:\n%s", data)
	}
	// 顺序必须是 daemon-reload → enable → restart。
	want := []string{"daemon-reload", "enable kube-apiserver.service", "restart kube-apiserver.service"}
	if strings.Join(sys.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("systemctl 调用序列 = %v, want %v", sys.calls, want)
	}
	if sys.reloaded != 1 {
		t.Fatalf("daemon-reload 次数 = %d", sys.reloaded)
	}
	_ = paths
}

func TestBinaryApplyRequiresUnit(t *testing.T) {
	r, _ := binaryRunner(t, &fakeSystemd{}, &fakeHealth{})
	if err := r.Apply(context.Background(), nil); err == nil {
		t.Fatal("空渲染结果必须拒绝")
	}
	if err := r.Apply(context.Background(), &RenderedSpec{Component: ComponentEtcd}); err == nil {
		t.Fatal("没有 unit 内容必须拒绝（binary 模式不能退化成静态 Pod）")
	}
}

func TestBinaryApplyRollsBackUnitOnUnhealthy(t *testing.T) {
	sys := &fakeSystemd{}
	r, paths := binaryRunner(t, sys, &fakeHealth{err: errors.New("一直起不来")})
	target := unitTarget(paths, ComponentAPIServer)

	// 旧 unit 先在位（模拟版本变更后的重启）。
	if err := os.MkdirAll(target[:strings.LastIndex(target, "/")], 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("[Service]\nExecStart=/usr/local/bin/kube-apiserver --old\n")
	if err := os.WriteFile(target, old, 0o644); err != nil {
		t.Fatal(err)
	}
	err := r.Apply(context.Background(), &RenderedSpec{Component: ComponentAPIServer, Unit: unitFor(ComponentAPIServer)})
	if err == nil {
		t.Fatal("健康检查失败必须返回错误")
	}
	if !strings.Contains(err.Error(), "回滚") {
		t.Fatalf("错误信息应说明已回滚: %v", err)
	}
	restored, _ := os.ReadFile(target)
	if string(restored) != string(old) {
		t.Fatalf("unit 未回滚:\n%s", restored)
	}
	// 回滚后必须重新 daemon-reload 并重启回上一份可用产物。
	joined := strings.Join(sys.calls, "|")
	if !strings.Contains(joined, "restart kube-apiserver.service") {
		t.Fatalf("回滚后应重启: %v", sys.calls)
	}
}

func TestBinaryApplyStartFailureRollsBack(t *testing.T) {
	sys := &fakeSystemd{failOn: "restart kube-scheduler.service"}
	r, paths := binaryRunner(t, sys, &fakeHealth{})
	err := r.Apply(context.Background(), &RenderedSpec{Component: ComponentScheduler, Unit: unitFor(ComponentScheduler)})
	if err == nil {
		t.Fatal("启动失败必须报错")
	}
	// 新 unit（原本不存在）必须被清理，避免留一个坏 unit 在系统里。
	if _, statErr := os.Stat(unitTarget(paths, ComponentScheduler)); !os.IsNotExist(statErr) {
		t.Fatal("新建的 unit 在启动失败后应被清理")
	}
}

func TestBinaryRestart(t *testing.T) {
	sys := &fakeSystemd{}
	r, _ := binaryRunner(t, sys, &fakeHealth{})
	ctx := context.Background()
	if err := r.Restart(ctx, ComponentControllerManager); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if !strings.Contains(strings.Join(sys.calls, "|"), "restart kube-controller-manager.service") {
		t.Fatalf("Restart 必须重启 unit: %v", sys.calls)
	}
}

// TestBinaryApplyRestartsOnlyWhenNeeded 固定“只有真的不同才重启”：
// unit 内容未变且服务在运行时只 enable、不 restart；未运行时 start；
// 调用方通过 RenderedSpec.Restart 要求重启（patch 升级、待重启标记）时才 restart。
func TestBinaryApplyRestartsOnlyWhenNeeded(t *testing.T) {
	spec := &RenderedSpec{Component: ComponentAPIServer, Unit: unitFor(ComponentAPIServer)}
	ctx := context.Background()

	t.Run("内容未变且在运行：不重启", func(t *testing.T) {
		sys := &fakeSystemd{active: true}
		r, paths := binaryRunner(t, sys, &fakeHealth{})
		if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unitTarget(paths, ComponentAPIServer), spec.Unit, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(ctx, spec); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		want := "daemon-reload|enable kube-apiserver.service"
		if got := strings.Join(sys.calls, "|"); got != want {
			t.Fatalf("systemctl 调用序列 = %q, want %q", got, want)
		}
	})

	t.Run("内容未变但未运行：start", func(t *testing.T) {
		sys := &fakeSystemd{active: false}
		r, paths := binaryRunner(t, sys, &fakeHealth{})
		if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unitTarget(paths, ComponentAPIServer), spec.Unit, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(ctx, spec); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		want := "daemon-reload|enable kube-apiserver.service|start kube-apiserver.service"
		if got := strings.Join(sys.calls, "|"); got != want {
			t.Fatalf("systemctl 调用序列 = %q, want %q", got, want)
		}
	})

	t.Run("内容未变但要求重启：restart", func(t *testing.T) {
		sys := &fakeSystemd{active: true}
		r, paths := binaryRunner(t, sys, &fakeHealth{})
		if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unitTarget(paths, ComponentAPIServer), spec.Unit, 0o644); err != nil {
			t.Fatal(err)
		}
		forced := *spec
		forced.Restart = true
		if err := r.Apply(ctx, &forced); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		want := "daemon-reload|enable kube-apiserver.service|restart kube-apiserver.service"
		if got := strings.Join(sys.calls, "|"); got != want {
			t.Fatalf("systemctl 调用序列 = %q, want %q", got, want)
		}
	})
}

func TestNewRunnerRequiresServiceManager(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	opts := Options{Paths: paths, Health: &fakeHealth{}}
	if _, err := NewRunner(opts, nil); err == nil {
		t.Fatal("缺少 systemd 必须报错")
	}
	r, err := NewRunner(opts, &fakeSystemd{})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if r == nil {
		t.Fatal("NewRunner returned nil")
	}
}

// TestNewSystemdRunner：phase 与 certs 共用的生产构造函数返回 systemd runner，
// 并且健康探针跟随 apiserver 端口。
func TestNewSystemdRunner(t *testing.T) {
	r, err := NewSystemdRunner(SystemdRunnerOptions{
		Paths: constants.Paths{Root: t.TempDir()}, APIServerPort: 16443,
	})
	if err != nil {
		t.Fatalf("NewSystemdRunner: %v", err)
	}
	if r == nil {
		t.Fatal("NewSystemdRunner returned nil")
	}
	br, ok := r.(*BinaryRunner)
	if !ok {
		t.Fatalf("期望 *BinaryRunner，实际 %T", r)
	}
	if got := defaultHealth(ComponentAPIServer, br.opts.APIServerPort).Address; got != "127.0.0.1:16443" {
		t.Fatalf("apiserver 健康地址 = %q, want 127.0.0.1:16443", got)
	}
}

// TestComponentHealthUsesConfiguredAPIServerPort 固定 apiserver 健康探针端口
// 跟随 controlPlane.apiServer.port；0 回退默认 6443。
func TestComponentHealthUsesConfiguredAPIServerPort(t *testing.T) {
	if got := ComponentHealth(ComponentAPIServer, 16443).Address; got != "127.0.0.1:16443" {
		t.Fatalf("apiserver 健康地址 = %q, want 127.0.0.1:16443", got)
	}
	if got := ComponentHealth(ComponentAPIServer, 0).Address; got != "127.0.0.1:6443" {
		t.Fatalf("默认 apiserver 健康地址 = %q, want 127.0.0.1:6443", got)
	}
}
