package controlplane

import (
	"context"
	"os"
	"strings"
	"testing"
)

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
