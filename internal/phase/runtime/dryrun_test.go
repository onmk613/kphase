package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/phase"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
)

// TestPhaseDryRunNeverCallsRun 固定 dry-run 的契约：Runner 在 dry-run 下只执行 Check，
// 从不调用 Run，因此 Run 内部不再有 c.DryRun 分支。这里经真实 Runner 走一遍，
// 确认 provider 没有被触碰、没有服务动作、没有写文件。
func TestPhaseDryRunNeverCallsRun(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	c.DryRun = true
	fp := newFakeProvider(root, installDir)
	svc := newPhaseServices()

	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	registry := phase.NewRegistry()
	if err := registry.Register(p); err != nil {
		t.Fatal(err)
	}
	summary, err := phase.NewRunner(registry, nil).Run(ctx, c, phase.Options{Only: []string{PhaseName}})
	if err != nil {
		t.Fatalf("dry-run runner: %v", err)
	}
	if len(summary.Results) != 1 || summary.Results[0].Done {
		t.Fatalf("dry-run 应报告 runtime phase 需要执行：%+v", summary.Results)
	}
	if calls := fp.allCalls(); len(calls) != 0 {
		t.Errorf("dry-run 不应调用 provider（Run/Install/ApplyConfig），实际 %v", calls)
	}
	if got := svc.recorded(); len(got) != 0 {
		t.Errorf("dry-run 不应有服务动作，实际 %v", got)
	}
	if files := filesUnder(t, root); len(files) != 0 {
		t.Errorf("dry-run 不应写任何文件，实际 %v", files)
	}
	if _, err := os.Stat(c.Paths.State()); !os.IsNotExist(err) {
		t.Errorf("dry-run 不应写 restart marker/状态目录：%v", err)
	}
}

// TestPhaseDescribeDryRunIsReadOnly：dry-run 预览只读——不调用 provider 的
// Install/ApplyConfig、不写文件、不动服务，但会说明将安装什么与是否重启。
func TestPhaseDescribeDryRunIsReadOnly(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(root, installDir)
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	lines, err := p.DescribeDryRun(ctx, c)
	if err != nil {
		t.Fatalf("DescribeDryRun: %v", err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"containerd", "CNI plugins", "runtime configuration", "not be restarted"} {
		if !strings.Contains(joined, want) {
			t.Errorf("预览应包含 %q：%v", want, lines)
		}
	}
	if calls := fp.allCalls(); len(calls) != 0 {
		t.Errorf("预览不应调用 provider，实际 %v", calls)
	}
	if len(svc.recorded()) != 0 || len(filesUnder(t, root)) != 0 {
		t.Errorf("预览不应有服务动作或写文件：%v %v", svc.recorded(), filesUnder(t, root))
	}
	// release 变化时预览应说明因二进制变化而重启。
	c.PreviousRelease = "v1.31.3-kp.1"
	lines, _ = p.DescribeDryRun(ctx, c)
	if !strings.Contains(strings.Join(lines, "\n"), "release changed") {
		t.Errorf("release 变化时预览应说明重启原因：%v", lines)
	}
}
