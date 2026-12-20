package runtime

import (
	"context"
	"path/filepath"
	"testing"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/phase"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
)

// TestPhaseMetadata 校验注册名与适用性。
func TestPhaseMetadata(t *testing.T) {
	p := &Phase{}
	if p.Applies(&phase.Context{}) {
		t.Error("没有 Host 时 runtime phase 不应适用")
	}
	if p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "m1", Roles: []clusterconfig.Role{clusterconfig.RoleMaster}}}) {
		t.Error("纯控制面 master 没有容器运行时")
	}
	for _, roles := range [][]clusterconfig.Role{{clusterconfig.RoleWorker}, {clusterconfig.RoleMaster, clusterconfig.RoleWorker}} {
		if !p.Applies(&phase.Context{Host: &clusterconfig.Host{Name: "n1", Roles: roles}}) {
			t.Errorf("roles %v 应该安装运行时", roles)
		}
	}
}

// TestPhaseRendersDesiredWithoutOverride 未注入 Spec 时走 render.DefaultBuilders
// 的完整渲染路径（证明 phase 与 desired 生成器接线正确）。
func TestPhaseRendersDesiredWithoutOverride(t *testing.T) {
	root := t.TempDir()
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	p := &Phase{
		Services: newPhaseServices(),
		Commands: &fakeRunnerForPhase{},
	}
	// 全新节点上二进制缺失：Check 必须返回 (false, nil) 而不是渲染错误。
	done, err := p.Check(context.Background(), c)
	if err != nil {
		t.Fatalf("Check 渲染 desired 失败: %v", err)
	}
	if done {
		t.Error("未安装运行时，Check 应为 false")
	}
}

// TestPhaseFreshNodeCheckRunCheck 覆盖“未就绪 → Run → 就绪”的幂等路径。
func TestPhaseFreshNodeCheckRunCheck(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	report := &recordingReporter{}
	c := testPhaseContext(t, cluster, root, report)
	fp := newFakeProvider(root, installDir)
	svc := newPhaseServices() // 尚未启动 / not started yet

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}

	done, err := p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("全新节点上 Check 应为 false")
	}

	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, call := range []string{"install", "apply"} {
		if !fp.called(call) {
			t.Errorf("Run 应调用 %s，实际调用 %v", call, fp.allCalls())
		}
	}
	want := []string{"daemon-reload", "enable:containerd", "start:containerd"}
	if got := svc.recorded(); !equalStrings(got, want) {
		t.Errorf("服务动作 = %v，期望 %v", got, want)
	}

	svc.active["containerd"] = true
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !done {
		t.Fatalf("Run 之后 Check 应为 true；provider 调用 %v", fp.allCalls())
	}
}

// TestPhaseRecordsConfigDecision 记录并上报重启 / 热加载判定。
func TestPhaseRecordsConfigDecision(t *testing.T) {
	cases := []struct {
		decision kphaseruntime.ConfigDecision
		wantMsg  string
	}{
		{kphaseruntime.DecisionRestart, "restart required"},
		{kphaseruntime.DecisionReload, "hot reload"},
		{kphaseruntime.DecisionNone, ""},
	}
	for _, tc := range cases {
		t.Run(string(tc.decision), func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			installDir := filepath.Join(root, "usr", "local", "bin")
			cluster := testCluster(t)
			report := &recordingReporter{}
			c := testPhaseContext(t, cluster, root, report)
			fp := newFakeProvider(root, installDir)
			fp.decision = tc.decision
			svc := newPhaseServices()

			p := &Phase{
				ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
				Services:        svc,
				ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
			}
			if err := p.Run(ctx, c); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !fp.called("apply") {
				t.Error("provider 应走 ApplyConfig")
			}
			plan := fp.lastPlan
			if plan == nil {
				t.Fatal("LastPlan 不应为 nil")
			}
			if plan.Decision != tc.decision {
				t.Errorf("记录的判定 = %s，期望 %s", plan.Decision, tc.decision)
			}
			if tc.wantMsg != "" && !report.contains(tc.wantMsg) {
				t.Errorf("上报消息应包含 %q，实际 %v", tc.wantMsg, report.messages())
			}
		})
	}
}
