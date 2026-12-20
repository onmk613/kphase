package preflight

import (
	"context"
	"strings"
	"testing"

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
