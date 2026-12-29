package controlplane

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/controlplane"
	"github.com/onmk613/kphase/internal/render"
)

// TestRunWritesAuditPolicyBeforeComponents 覆盖真实环境踩到的坑：apiserver 的
// --audit-policy-file 指向 /etc/kubernetes/audit/policy.yaml，这个文件不在
// control-plane runner 管理的 unit 集合里，必须由本 phase 自己写；漏写时 apiserver 会在启动时直接 crash-loop
func TestRunWritesAuditPolicyBeforeComponents(t *testing.T) {
	_, pc, spec, runner := testSetup(t, "m1")

	// 渲染结果里必须有审计策略，且它归 apiserver 组件、是配置文件类型。
	policyPath := pc.Paths.Resolve("/etc/kubernetes/audit/policy.yaml")
	policy, ok := spec.Find(policyPath)
	if !ok {
		t.Fatalf("渲染结果缺少审计策略 %s（controlPlane.security.audit 默认开启）", policyPath)
	}
	if policy.Kind != render.KindConfig {
		t.Fatalf("审计策略应为配置文件类型，实际 %v", policy.Kind)
	}

	p := newTestPhase(runner, noInstall)
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatalf("Run 之后审计策略必须已落盘: %v", err)
	}
	if string(got) != string(policy.Content) {
		t.Fatalf("审计策略内容与渲染结果不一致:\n%s", got)
	}
	if info, err := os.Stat(policyPath); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("审计策略权限 = %04o，期望 0600", info.Mode().Perm())
	}

	// 幂等：内容一致时再次 Run 不应产生新的备份/写入。
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("第二次 Run: %v", err)
	}
	if got2, err := os.ReadFile(policyPath); err != nil || string(got2) != string(policy.Content) {
		t.Fatalf("第二次 Run 之后内容不应变化: %v", err)
	}
}

// TestRunRestartsAPIServerWhenOnlyAuditPolicyChanges 固定 P2-2：审计策略只在
// apiserver 启动时读取。只改策略内容、不重启时，repair 会立刻被 Check 判完成，
// 运行中的 apiserver 却仍用旧策略。Apply 必须把 side file 的 ActionRestart
// 转成 apiserver 的 Restart。
func TestRunRestartsAPIServerWhenOnlyAuditPolicyChanges(t *testing.T) {
	_, pc, _, runner := testSetup(t, "m1")
	p := newTestPhase(runner, noInstall)
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("首次 Run: %v", err)
	}
	runner.restarts = nil

	pc.Cluster.ControlPlane.Audit.Policy = "apiVersion: audit.k8s.io/v1\nkind: Policy\nrules:\n- level: None\n"
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("审计策略变更 Run: %v", err)
	}
	if !slices.Contains(runner.restarts, controlplane.ComponentAPIServer) {
		t.Fatalf("仅审计策略内容变化时必须重启 kube-apiserver，restarts=%v", runner.restarts)
	}
	for _, comp := range []controlplane.Component{controlplane.ComponentControllerManager, controlplane.ComponentScheduler} {
		if slices.Contains(runner.restarts, comp) {
			t.Errorf("仅审计策略变化不应重启 %s：%v", comp, runner.restarts)
		}
	}
}
