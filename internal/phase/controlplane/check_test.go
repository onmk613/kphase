package controlplane

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/onmk613/kphase/internal/controlplane"
)

func TestCheckRequiresHashAndHealth(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	ctx := context.Background()

	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("尚未应用时不能报告完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("应用后 Check(done=%v err=%v)", done, err)
	}
	// 组件不健康时必须重跑（文件对但进程没起来）。
	runner.healthy[controlplane.ComponentScheduler] = errors.New("scheduler 不健康")
	done, err = p.Check(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("组件不健康时不能报告完成")
	}
}

// TestCheckDetectsUnitDrift：unit 内容被改（extraArgs/审计开关变更后未重启）
// 时 Check 必须返回 false，否则 node repair 会静默跳过。
func TestCheckDetectsUnitDrift(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	done, err := p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("Run 后 Check 应为 true（done=%v err=%v）", done, err)
	}
	unit := pc.Paths.Resolve("/etc/systemd/system/kube-apiserver.service")
	if err := os.WriteFile(unit, []byte("drifted"), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("unit 内容漂移时 Check 必须为 false")
	}
}
