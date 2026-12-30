package preflight

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/hostinit"
)

func TestFailuresAreReportedWithRemediation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*hostinit.Facts, *Phase)
		want   string
	}{
		{
			name:   "cgroup v1 且没有 cgroup 挂载",
			mutate: func(f *hostinit.Facts, _ *Phase) { f.CgroupVersion = "unknown" },
			want:   "cgroup",
		},
		{
			name: "缺少必需命令",
			mutate: func(_ *hostinit.Facts, p *Phase) {
				p.CommandLookup = fakeCommands{missing: map[string]bool{"systemctl": true}}
			},
			want: "commands",
		},
		{
			name:   "内核过旧",
			mutate: func(f *hostinit.Facts, _ *Phase) { f.KernelVersion = "4.18.0"; f.KernelMajorMinor = "4.18" },
			want:   "kernel",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pc := testContext(t)
			facts := healthyFacts()
			p := healthyPhase(facts)
			tc.mutate(facts, p)
			err := p.Run(context.Background(), pc)
			if err == nil {
				t.Fatalf("期望预检失败（%s）", tc.want)
			}
			if !strings.Contains(err.Error(), "preflight failed") {
				t.Fatalf("错误信息应说明预检失败: %v", err)
			}
		})
	}
}

// TestContainerizedIsOnlyAWarning: 容器化会让安装变得不可靠，但不是硬失败——
// 有些团队确实在特权容器里跑控制面（例如 CI 或嵌套虚拟化环境）。
func TestContainerizedIsOnlyAWarning(t *testing.T) {
	pc := testContext(t)
	facts := healthyFacts()
	facts.Containerized = true
	if err := healthyPhase(facts).Run(context.Background(), pc); err != nil {
		t.Fatalf("容器化应只是警告: %v", err)
	}
}

func TestPortBusyFails(t *testing.T) {
	pc := testContext(t)
	p := healthyPhase(healthyFacts())
	p.PortChecker = busyPorts{}
	if err := p.Run(context.Background(), pc); err == nil {
		t.Fatal("端口被占用时必须失败")
	}
}

// TestPortBusyByActiveManagedUnitAllowed: 中断的 init/join 重跑时，上一轮
// 启动的 kphase 托管服务仍在监听对应端口，不能阻断续跑/重试。
func TestPortBusyByActiveManagedUnitAllowed(t *testing.T) {
	pc := testContext(t)
	p := healthyPhase(healthyFacts())
	p.PortChecker = busyPorts{}
	p.UnitActive = func(_ context.Context, unit string) (bool, error) {
		return unit == constants.ComponentAPIServer+".service", nil
	}
	// 端口豁免只对 kphase 托管过的节点生效：未完成的安装记录（或 node.yaml）
	// 是"上一轮自己启动的服务"的前提。
	intent := pc.Paths.InstallIntent()
	if err := os.MkdirAll(filepath.Dir(intent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(intent, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("续跑/重试时不应因自身服务占用端口而失败: %v", err)
	}
}

// TestPortBusyByActiveUnitOnUnmanagedHostFails: 没有 node.yaml / 安装记录时，
// 同名 unit active（例如 kubeadm 安装的 kube-apiserver）不能作为豁免依据。
func TestPortBusyByActiveUnitOnUnmanagedHostFails(t *testing.T) {
	pc := testContext(t)
	p := healthyPhase(healthyFacts())
	p.PortChecker = busyPorts{}
	p.UnitActive = func(_ context.Context, unit string) (bool, error) {
		return unit == constants.ComponentAPIServer+".service", nil
	}
	if err := p.Run(context.Background(), pc); err == nil {
		t.Fatal("非 kphase 托管节点上端口被占用必须失败")
	}
}

// TestPortBusyByInactiveManagedUnitFails: 端口对应的托管 unit 没有运行，
// 说明占用者是别人，仍必须失败。
func TestPortBusyByInactiveManagedUnitFails(t *testing.T) {
	pc := testContext(t)
	p := healthyPhase(healthyFacts())
	p.PortChecker = busyPorts{}
	if err := p.Run(context.Background(), pc); err == nil {
		t.Fatal("托管 unit 未运行时端口被占用必须失败")
	}
}
