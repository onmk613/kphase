package controlplane

import (
	"context"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestCheckInBinaryModeRequiresUnits 覆盖 binary 模式的 Check。
// Check 必须覆盖 systemd unit：只看静态 Pod 清单时，binary 模式下清单永远不存在，
// phase 会被误判为完成并跳过，apiserver 的二进制与 unit 都不会被安装
// （真机实测：直到 mark-control-plane 以连接被拒才暴露）。
func TestCheckInBinaryModeRequiresUnits(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, func(context.Context, *phase.Context, string) (bool, error) { return false, nil })
	done, err := p.Check(context.Background(), pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("binary 模式下没有 unit 时 Check 必须为 false（否则 control-plane 被跳过）")
	}
}

// TestRunInBinaryModeAppliesUnits 覆盖 binary 模式的 Run：binary 模式下期望状态里
// 没有静态 Pod 清单（只有 systemd unit），Run 必须处理 unit，否则 control-plane
// 跑完却什么都没应用（真机实测：apiserver unit inactive、无日志）。
func TestRunInBinaryModeAppliesUnits(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, func(context.Context, *phase.Context, string) (bool, error) { return false, nil })
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(runner.applied) == 0 {
		t.Fatal("binary 模式必须把 unit 应用到 runner，实际一个都没应用")
	}
	for _, component := range runner.applied {
		if len(runner.units[component]) == 0 {
			t.Fatalf("%s 没有带上 unit 内容（binary 模式的期望产物是 unit）", component)
		}
	}
}
