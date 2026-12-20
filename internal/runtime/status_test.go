package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/render"
)

// TestContainerdStatusUsesCtr 用 ctr 确认 containerd API，并计算受管配置摘要。
func TestContainerdStatusUsesCtr(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	spec := managedSpecFor(t, paths, "version = 2\n", nil)
	cfgPath := render.ContainerdConfigPathAt(paths)
	writeTestFile(t, cfgPath, "version = 2\n", 0o644)
	// probe 会在 root 下检查 socket 文件。
	socketPath := paths.Resolve("/run/containerd/containerd.sock")
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socketPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	svc := newFakeServices(DefaultServiceName)
	cmd := &fakeRunner{}
	prov := newTestContainerdProvider(t, containerdOptions(root, svc, cmd))

	st, err := prov.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Running {
		t.Error("Running 应为 true")
	}
	if st.ConfigHash != DesiredConfigHash(spec) {
		t.Errorf("ConfigHash = %s，期望 %s", st.ConfigHash, DesiredConfigHash(spec))
	}
	if !strings.Contains(st.Message, "is running") {
		t.Errorf("Message = %q，应包含运行状态", st.Message)
	}
	last := cmd.lastCall()
	if len(last) != 4 || !strings.HasSuffix(last[0], "/ctr") || last[1] != "--address" || last[2] != socketPath || last[3] != "version" {
		t.Errorf("ctr 调用参数不正确: %v", last)
	}
}

// TestContainerdStatusCtrMissingFallsBack ctr 缺失时仍以 systemd + socket 判断。
func TestContainerdStatusCtrMissingFallsBack(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	socketPath := paths.Resolve("/run/containerd/containerd.sock")
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socketPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	svc := newFakeServices(DefaultServiceName)
	cmd := &fakeRunner{fn: func(name string, _ []string) ([]byte, error) {
		return nil, fmt.Errorf("%w: %s", ErrCommandNotFound, name)
	}}
	prov := newTestContainerdProvider(t, containerdOptions(root, svc, cmd))

	st, err := prov.Status(context.Background())
	if err != nil {
		t.Fatalf("ctr 缺失不应报错: %v", err)
	}
	if !st.Running {
		t.Error("Running 应为 true")
	}
	if !strings.Contains(st.Message, "ctr not found") {
		t.Errorf("Message = %q", st.Message)
	}
}

// TestContainerdStatusServiceQueryFails systemd 查询失败时冒泡。
func TestContainerdStatusServiceQueryFails(t *testing.T) {
	root := t.TempDir()
	svc := newFakeServices()
	svc.fail["is-active:"+DefaultServiceName] = errors.New("systemd 不可用")
	prov := newTestContainerdProvider(t, containerdOptions(root, svc, &fakeRunner{}))
	if _, err := prov.Status(context.Background()); err == nil {
		t.Fatal("unit 状态查询失败应返回错误")
	}
}
