package controlplane

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestDescribeDryRunIsReadOnly：dry-run 预览不写 unit、不调 Apply，但会说明
// 每个组件是将写入（restart）还是不动。
func TestDescribeDryRunIsReadOnly(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	lines, err := p.DescribeDryRun(context.Background(), pc)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"kubectl", "kube-apiserver", "restart", "encryption config"} {
		if !strings.Contains(joined, want) {
			t.Errorf("预览应包含 %q：%v", want, lines)
		}
	}
	if len(runner.applied) != 0 {
		t.Fatalf("dry-run 预览不应调用 Apply: %v", runner.applied)
	}
	if _, err := os.Stat(pc.Paths.Resolve("/etc/systemd/system/kube-apiserver.service")); !os.IsNotExist(err) {
		t.Fatal("dry-run 预览不得写 unit")
	}

	// 已应用后：预览应说明不重启；release 变化时应说明因二进制变化而重启。
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lines, _ = p.DescribeDryRun(context.Background(), pc)
	if !strings.Contains(strings.Join(lines, "\n"), "not restarting") {
		t.Errorf("已应用且无变化时预览应说明不重启：%v", lines)
	}
	pc.PreviousRelease, pc.Release = pc.Release, "v1.31.5-kp.1"
	lines, _ = p.DescribeDryRun(context.Background(), pc)
	if !strings.Contains(strings.Join(lines, "\n"), "release changed") {
		t.Errorf("release 变化时预览应说明因二进制变化而重启：%v", lines)
	}
}
