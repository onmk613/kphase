package hostinit

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/hostinit"
	"github.com/onmk613/kphase/internal/phase"
)

// TestRunOnlyAppliesPendingSteps 固定步骤级 diff：第二次 Run 只重写漂移的步骤，
// 已在位的文件/sysctl/模块/hook 不会重写或重跑。
func TestRunOnlyAppliesPendingSteps(t *testing.T) {
	pc := testContext(t)
	pc.Cluster.Hooks.PreHostInit = []string{"echo first"}
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	ctx := context.Background()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	hookRuns := countCommand(ap, "sh -c echo first")
	if hookRuns != 1 {
		t.Fatalf("首次 Run 应执行 preHostInit 钩子 1 次，实际 %d", hookRuns)
	}
	// 第二次 Run：全部在位，什么都不执行。
	before := len(ap.commands) + len(ap.ops)
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("二次 Run: %v", err)
	}
	if len(ap.commands)+len(ap.ops) != before {
		t.Fatalf("全部在位时不应重写任何步骤：commands=%v", ap.commands)
	}
	if countCommand(ap, "sh -c echo first") != 1 {
		t.Fatal("未变化的钩子不应重跑")
	}
	// 一个文件漂移：只重写它，其他步骤与钩子不动。
	modulesPath := pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")
	ap.files[modulesPath] = []byte("drifted\n")
	ap.opsReset()
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("修复 Run: %v", err)
	}
	ops := ap.ops
	if len(ops) != 1 || ops[0] != "write:"+modulesPath {
		t.Fatalf("只应重写漂移的文件，实际操作 %v", ops)
	}
	// 钩子命令变化：按摘要判定为未执行，重跑一次并记录新摘要。
	pc.Cluster.Hooks.PreHostInit = []string{"echo second"}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("钩子变化后的 Run: %v", err)
	}
	if countCommand(ap, "sh -c echo second") != 1 {
		t.Fatal("命令变化的钩子应重跑")
	}
	loaded, err := hostinit.Load(pc.Paths.HostInitRecord())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range loaded.Entries {
		if e.Kind == hostinit.KindHook && e.After == hookDigestOf("echo second") {
			found = true
			if e.Target != "echo second" || e.Revertible {
				t.Fatalf("hook 记录应为预览 + 摘要且不可还原：%+v", e)
			}
		}
	}
	if !found {
		t.Fatal("journal 应记录新命令的 hook 摘要")
	}
}

func TestAppliesEverywhere(t *testing.T) {
	pc := testContext(t)
	if !(&Phase{}).Applies(pc) {
		t.Fatal("每个节点都需要 host-init")
	}
}

func TestRunAppliesPlanAndWritesJournal(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	ctx := context.Background()

	done, err := p.Check(ctx, pc)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("空 journal 时不应报告完成")
	}
	if err := p.Run(ctx, pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// journal 落盘。
	journalPath := pc.Paths.HostInitRecord()
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("hostinit.json 未写入: %v", err)
	}
	loaded, err := hostinit.Load(journalPath)
	if err != nil || loaded == nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Entries) == 0 {
		t.Fatal("journal 为空")
	}
	// 关键动作确实被执行。
	if len(ap.modules) == 0 {
		t.Error("未加载任何内核模块")
	}
	if _, ok := ap.sysctls["net.ipv4.ip_forward"]; !ok {
		t.Errorf("未设置 ip_forward（已设置：%v）", ap.sysctls)
	}
	if _, ok := ap.files[pc.Paths.Resolve("/etc/modules-load.d/kphase.conf")]; !ok {
		t.Error("未写入 modules-load.d")
	}
	if _, ok := ap.files[pc.Paths.Resolve("/etc/sysctl.d/99-kphase.conf")]; !ok {
		t.Error("未写入 sysctl.d")
	}
	// 再次 Check 应通过（journal 覆盖全部步骤且 swap 已关闭）。
	done, err = p.Check(ctx, pc)
	if err != nil || !done {
		t.Fatalf("Run 后 Check(done=%v err=%v)", done, err)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	pc := testContext(t)
	pc.DryRun = true
	ap := newFakeApplier()
	p := &Phase{Applier: ap}
	reg := phase.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	if _, err := phase.NewRunner(reg, nil).Run(context.Background(), pc, phase.Options{}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(ap.files) != 0 || len(ap.modules) != 0 {
		t.Fatal("dry-run 不得修改主机")
	}
	if _, err := os.Stat(pc.Paths.HostInitRecord()); !os.IsNotExist(err) {
		t.Fatal("dry-run 不得写 journal")
	}
}

func TestApplyFailureIsReported(t *testing.T) {
	pc := testContext(t)
	ap := newFakeApplier()
	ap.failOn = "write"
	p := &Phase{Applier: ap}
	err := p.Run(context.Background(), pc)
	if err == nil {
		t.Fatal("写入失败必须报错")
	}
	if !strings.Contains(err.Error(), "主机变更") && !strings.Contains(err.Error(), "应用步骤") {
		t.Fatalf("错误信息应指出失败的步骤: %v", err)
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	pc := testContext(t)
	p := &Phase{}
	first, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.steps(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != len(second) {
		t.Fatalf("两次 Plan 的步骤数不同: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].ID != second[i].ID {
			t.Fatalf("Plan 顺序不稳定: %s vs %s", first[i].ID, second[i].ID)
		}
	}
}
