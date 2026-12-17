package controlplane

import (
	"context"
	"testing"

	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/phase"
)

// TestPatchUpgradeRestartsComponents：unit 未变但 release 变了（或二进制被替换），
// Run 必须把 Restart=true 传给 runner；同 release 的幂等重跑则不重启。
func TestPatchUpgradeRestartsComponents(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	if done, err := p.Check(ctx, pc); err != nil || !done {
		t.Fatalf("首次 Run 后 Check 应为完成（done=%v err=%v）", done, err)
	}

	// 同 release、二进制未变：Restart=false（unit 未变，Apply 自己也不会 restart）。
	runner.applied, runner.restarts = nil, nil
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("幂等 Run: %v", err)
	}
	if len(runner.restarts) != 0 {
		t.Fatalf("同 release 幂等重跑不应要求重启：%v", runner.restarts)
	}

	// release 变化：Check 必须为 false；Run 要求重启全部组件。
	pc.PreviousRelease, pc.Release = pc.Release, "v1.31.5-kp.1"
	if done, err := p.Check(ctx, pc); err != nil || done {
		t.Fatalf("release 变化时 Check 必须为 false（done=%v err=%v）", done, err)
	}
	runner.applied, runner.restarts = nil, nil
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("升级 Run: %v", err)
	}
	want := []controlplane.Component{controlplane.ComponentAPIServer, controlplane.ComponentControllerManager, controlplane.ComponentScheduler}
	if len(runner.restarts) != len(want) {
		t.Fatalf("升级后应要求重启全部组件，实际 %v", runner.restarts)
	}

	// 二进制被替换但 release 相同（例如上次升级中断后续跑）：同样要求重启。
	pc.PreviousRelease = pc.Release
	p.install = func(context.Context, *phase.Context, string) (bool, error) { return true, nil }
	runner.restarts = nil
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("二进制变化 Run: %v", err)
	}
	if len(runner.restarts) != len(want) {
		t.Fatalf("二进制被替换时应要求重启全部组件，实际 %v", runner.restarts)
	}
}

// TestCheckHonorsPendingRestartMarker：写文件后重启失败留下的 marker 必须让
// Check 返回 false，直到 Run 完成重启并清掉标记。
func TestCheckHonorsPendingRestartMarker(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := phase.WriteRestartMarker(pc, restartMarkerName, []string{"kube-apiserver"}, "test"); err != nil {
		t.Fatal(err)
	}
	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("存在待重启标记时 Check 必须为 false")
	}
}
