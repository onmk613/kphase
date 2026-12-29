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

// TestPostRuntimeHooksRetryAfterFailureAndConfigChange 固定两条契约：
// 钩子失败后下一次 repair 必须重试；钩子命令变化后也必须重新执行。
func TestPostRuntimeHooksRetryAfterFailureAndConfigChange(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	sentinel := filepath.Join(root, "hook-ready")
	cluster.Node.Hooks.PostRuntime = []string{"test -f " + sentinel}
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(root, installDir)
	svc := newPhaseServices()
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}

	if err := p.Run(ctx, c); err == nil || !strings.Contains(err.Error(), "postRuntime hook failed") {
		t.Fatalf("hook 失败必须让 Run 报错: %v", err)
	}
	if done, err := p.Check(ctx, c); err != nil || done {
		t.Fatalf("hook 失败后 Check = (%v, %v), want (false, nil)", done, err)
	}

	if err := os.WriteFile(sentinel, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("满足条件后重试 hook 应成功: %v", err)
	}
	svc.active["containerd"] = true
	if done, err := p.Check(ctx, c); err != nil || !done {
		t.Fatalf("hook 成功后 Check = (%v, %v), want (true, nil)", done, err)
	}

	cluster.Node.Hooks.PostRuntime = []string{"true"}
	if done, err := p.Check(ctx, c); err != nil || done {
		t.Fatalf("hook 命令变化后 Check = (%v, %v), want (false, nil)", done, err)
	}
	if err := p.Run(ctx, c); err != nil {
		t.Fatalf("hook 命令变化后 Run: %v", err)
	}
	if done, err := p.Check(ctx, c); err != nil || !done {
		t.Fatalf("新 hook 成功后 Check = (%v, %v), want (true, nil)", done, err)
	}
}
