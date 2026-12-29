package controlplane

import (
	"context"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestCheckRequiresUnits 固定 Check 必须覆盖 systemd unit；漏检时 phase 会被
// 误判为完成并跳过，apiserver 的二进制与 unit 都不会被安装。
func TestCheckRequiresUnits(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, func(context.Context, *phase.Context, string) (bool, error) { return false, nil })
	done, err := p.Check(context.Background(), pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("没有 unit 时 Check 必须为 false（否则 control-plane 被跳过）")
	}
}

// TestRunAppliesUnits 固定 Run 必须把渲染出的 systemd unit 应用到 runner，
// 否则 control-plane 跑完却什么都没应用。
func TestRunAppliesUnits(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, func(context.Context, *phase.Context, string) (bool, error) { return false, nil })
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(runner.applied) == 0 {
		t.Fatal("必须把 unit 应用到 runner，实际一个都没应用")
	}
	for _, component := range runner.applied {
		if len(runner.units[component]) == 0 {
			t.Fatalf("%s 没有带上 unit 内容", component)
		}
	}
}
