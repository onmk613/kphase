package hostinit

import (
	"context"
	"testing"
)

func hookTestStep(id, command string) Step {
	return Step{ID: id, Kind: KindHook, Payload: HookPayload{Command: command}}
}

// TestVerifyHookUsesLatestRecord 固定旧 journal 里同一 StepID 可能残留多条
// hook 记录时，不能因为更早的 A 摘要命中就判完成：只认最新一条。
func TestVerifyHookUsesLatestRecord(t *testing.T) {
	stepA := hookTestStep("hook-1", "echo a")
	stepB := hookTestStep("hook-1", "echo b")
	j := &Journal{Entries: []Entry{
		{StepID: "hook-1", Kind: KindHook, Target: hookPreview("echo a"), After: hookDigest("echo a")},
		{StepID: "hook-1", Kind: KindHook, Target: hookPreview("echo b"), After: hookDigest("echo b")},
	}}
	if verifyHook(j, stepA, HookPayload{Command: "echo a"}) {
		t.Fatal("最新记录是 B 时，旧的 A 记录不能算已执行")
	}
	if !verifyHook(j, stepB, HookPayload{Command: "echo b"}) {
		t.Fatal("最新记录 B 应算已执行")
	}

	// 重新记录 A（模拟重新执行）应合并旧记录，并且只留最新 A。
	if err := j.Record(Entry{StepID: "hook-1", Kind: KindHook, Target: hookPreview("echo a"), After: hookDigest("echo a")}); err != nil {
		t.Fatal(err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("重写 A 后应合并旧 hook 记录：%+v", j.Entries)
	}
	if !verifyHook(j, stepA, HookPayload{Command: "echo a"}) {
		t.Fatal("重新执行后的最新 A 应算已执行")
	}
}

// TestApplyHookAtoBtoAIsPending 是 A→B→A 的完整回归：执行 A、改为 B 执行后，
// 配置改回 A 时 A 必须重新待执行，不能因 journal 里残留的旧 A 记录被跳过；
// 重新执行 A 后记录仍只有一条（普通幂等重复也不增长）。
func TestApplyHookAtoBtoAIsPending(t *testing.T) {
	ctx := context.Background()
	ap := NewFakeApplier()
	j := NewMemory()
	stepA := hookTestStep("hook-1", "echo a")
	stepB := hookTestStep("hook-1", "echo b")

	if err := ApplyWithOptions(ctx, []Step{stepA}, ap, j, ApplyOptions{}); err != nil {
		t.Fatalf("apply A: %v", err)
	}
	if err := ApplyWithOptions(ctx, []Step{stepB}, ap, j, ApplyOptions{}); err != nil {
		t.Fatalf("apply B: %v", err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("A→B 后应只剩最新的 B 记录：%+v", j.Entries)
	}

	if ok, err := VerifyWithJournal(ctx, j, []Step{stepA}, ap, true); err != nil || ok {
		t.Fatalf("A→B→A 后旧的 A 记录不能判完成：ok=%v err=%v entries=%+v", ok, err, j.Entries)
	}
	pending, err := PendingSteps(ctx, j, []Step{stepA}, ap, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != stepA.ID {
		t.Fatalf("A→B→A 后 A 必须是待执行步骤：%+v", pending)
	}

	if err := ApplyWithOptions(ctx, []Step{stepA}, ap, j, ApplyOptions{}); err != nil {
		t.Fatalf("re-apply A: %v", err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("重新执行 A 后不应增加记录：%+v", j.Entries)
	}
	if pending, err = PendingSteps(ctx, j, []Step{stepA}, ap, true); err != nil || len(pending) != 0 {
		t.Fatalf("重新执行 A 后应无待执行步骤：pending=%+v err=%v", pending, err)
	}

	// 普通幂等重复 A：再次记录同一个 A 仍不增长。
	if err := ApplyWithOptions(ctx, []Step{stepA}, ap, j, ApplyOptions{}); err != nil {
		t.Fatalf("repeat A: %v", err)
	}
	if len(j.Entries) != 1 {
		t.Fatalf("普通幂等重复 A 不应让 journal 增长：%+v", j.Entries)
	}
}
