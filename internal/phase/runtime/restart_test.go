package runtime

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestPhaseRestartsWhenRuntimeRewritten 固定：Install 改写了运行时二进制/unit 时，
// 即使配置未变（DecisionNone）也要 restart containerd——正在跑的进程仍是旧文件。
func TestPhaseRestartsWhenRuntimeRewritten(t *testing.T) {
	for _, tc := range []struct {
		name       string
		decision   kphaseruntime.ConfigDecision
		rewrote    bool
		wantAction string
	}{
		{"binaries rewritten, config unchanged", kphaseruntime.DecisionNone, true, "restart:containerd"},
		{"config restart is ApplyConfig's job", kphaseruntime.DecisionRestart, false, "start:containerd"},
		{"config restart already covers rewritten binaries (no double restart)", kphaseruntime.DecisionRestart, true, "start:containerd"},
		{"nothing changed", kphaseruntime.DecisionNone, false, "start:containerd"},
		{"certs.d reload only", kphaseruntime.DecisionReload, false, "start:containerd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			installDir := filepath.Join(root, "usr", "local", "bin")
			cluster := testCluster(t)
			c := testPhaseContext(t, cluster, root, output.Discard())
			fp := newFakeProvider(cluster, root, installDir)
			fp.decision = tc.decision
			fp.rewrote = tc.rewrote
			svc := newPhaseServices()
			p := &Phase{
				ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
				Services:        svc,
				ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
			}
			if err := p.Run(ctx, c); err != nil {
				t.Fatalf("Run: %v", err)
			}
			recorded := svc.recorded()
			restarts := 0
			for _, action := range recorded {
				if action == "restart:containerd" {
					restarts++
				}
			}
			if tc.wantAction == "restart:containerd" && restarts != 1 {
				t.Fatalf("期望恰好一次 restart:containerd，实际 %v", recorded)
			}
			if tc.wantAction == "start:containerd" && !equalStrings(recorded, []string{"daemon-reload", "enable:containerd", "start:containerd"}) {
				t.Fatalf("期望 start 而非 restart，实际 %v", recorded)
			}
		})
	}
}

// TestRuntimeDaemonReloadBeforeApplyConfig 固定 P1-2：ApplyConfig 的
// DecisionRestart 会直接 systemctl restart containerd。unit 被 Install 改写时
// 必须先 daemon-reload，否则 systemd 用内存中的旧 unit 重启，之后 start 对
// active unit 是 no-op，新 unit 内容永远不生效。
func TestRuntimeDaemonReloadBeforeApplyConfig(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionRestart
	svc := newPhaseServices()
	var atApply []string
	fp.onApply = func() { atApply = svc.recorded() }
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Contains(atApply, "daemon-reload") {
		t.Fatalf("ApplyConfig 触发 restart 之前必须先 daemon-reload，实际此时 actions=%v", atApply)
	}
}

// TestPhaseRestartsOnPatchUpgrade 固定：release 变化（PreviousRelease 与
// Release 不同）即使配置与二进制都未变化也重启 containerd。
func TestPhaseRestartsOnPatchUpgrade(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	c.PreviousRelease = "v1.31.3-kp.1"
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionNone
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Contains(svc.recorded(), "restart:containerd") {
		t.Fatalf("期望 restart:containerd，实际 %v", svc.recorded())
	}
}

// TestRuntimeRunRetriesPendingRestart：上次“写配置后重启失败”的标记必须让
// 本次 Run 补一次 restart（即使 ApplyConfig 判定无变化）。
func TestRuntimeRunRetriesPendingRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	fp.decision = kphaseruntime.DecisionNone
	svc := newPhaseServices()
	svc.active["containerd"] = true
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := phase.WriteRestartMarker(c, restartMarkerName, []string{"containerd"}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "restart:containerd"
	if slices.Contains(svc.recorded(), want) {
		return
	}
	t.Fatalf("Run 应补 restart，实际动作 %v", svc.recorded())
}
