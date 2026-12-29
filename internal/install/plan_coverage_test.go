package install

import (
	"testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestEveryCanonicalPhaseIsReachable 防止新增 phase 只登记进 CanonicalOrder，
// 却漏加进所有 phaseBases/phasePlans：现有测试只验证“计划中的名字合法、顺序
// 正确”，不会发现一个永远不被调度的 phase。
func TestEveryCanonicalPhaseIsReachable(t *testing.T) {
	reachable := map[string]bool{}
	for _, names := range phasePlans {
		for _, name := range names {
			reachable[name] = true
		}
	}
	for _, name := range phase.CanonicalOrder {
		if !reachable[name] {
			t.Errorf("phase %q 在 CanonicalOrder 中但没有任何 action/role 计划会执行它", name)
		}
	}
}
