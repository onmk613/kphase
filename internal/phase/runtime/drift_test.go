package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
	"github.com/onmk613/kphase/internal/render"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
	"github.com/onmk613/kphase/internal/util/output"
)

// TestPhaseCheckDetectsConfigDrift 配置漂移时 Check 为 false。
func TestPhaseCheckDetectsConfigDrift(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices("containerd")

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := fp.Install(ctx); err != nil {
		t.Fatal(err)
	}
	fp.spec = &render.Spec{} // 摘要为空 → 与期望不一致 / empty hash → mismatch with desired
	done, err := p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Error("配置漂移时 Check 应为 false")
	}
}

// TestRuntimeCheckDetectsUnitDriftAndPendingRestart：containerd.service 不在
// render.Spec 里，Check 必须单独比较它；写后未重启的 marker 也必须让 Check 为 false。
func TestRuntimeCheckDetectsUnitDriftAndPendingRestart(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, output.Discard())
	fp := newFakeProvider(cluster, root, installDir)
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	svc.active["containerd"] = true
	done, err := p.Check(ctx, c)
	if err != nil || !done {
		t.Fatalf("Run 后 Check 应为 true（done=%v err=%v）", done, err)
	}
	unitPath := c.Paths.Resolve(kphaseruntime.UnitPath)
	if err := os.WriteFile(unitPath, []byte("drifted"), 0o644); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("containerd.service 漂移时 Check 必须为 false")
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := phase.WriteRestartMarker(c, restartMarkerName, []string{"containerd"}, "test"); err != nil {
		t.Fatal(err)
	}
	done, err = p.Check(ctx, c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if done {
		t.Fatal("存在待重启标记时 Check 必须为 false")
	}
}
