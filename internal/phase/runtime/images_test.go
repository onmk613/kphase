package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/ocilayout"
	"github.com/onmk613/kphase/internal/phase"
	kphaseruntime "github.com/onmk613/kphase/internal/runtime"
)

// phaseImagesFixture 是镜像收敛测试的完整环境：runtime 已安装并配置，
// 镜像布局与 sentinel 可按需创建，containerd 查询由 fakeProvider 控制。
type phaseImagesFixture struct {
	ctx  context.Context
	c    *phase.Context
	fp   *fakeProvider
	svc  *phaseServices
	p    *Phase
	cmd  *phaseImageCommands
	refs []string
}

// phaseImageCommands 是 phase 测试用的 ctr 执行器：只记录调用并返回成功。
type phaseImageCommands struct {
	mu    sync.Mutex
	calls [][]string
}

// Run 实现 kphaseruntime.CommandRunner。
func (r *phaseImageCommands) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string{name}, args...))
	r.mu.Unlock()
	return nil, nil
}

// importCount 返回 ctr images import 被调用的次数。
func (r *phaseImageCommands) importCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, call := range r.calls {
		for _, arg := range call {
			if arg == "import" {
				n++
				break
			}
		}
	}
	return n
}

// writePhaseImagesFile 写一个测试文件（自动建目录）。
func writePhaseImagesFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录 %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写 %s: %v", path, err)
	}
}

// writeRuntimeImagesLayout 在物料目录里造出当前 release 的 OCI layout 与 .complete。
func writeRuntimeImagesLayout(t *testing.T, c *phase.Context, refs ...string) {
	t.Helper()
	dir := imagesLayout(c)
	type manifest struct {
		MediaType   string            `json:"mediaType"`
		Digest      string            `json:"digest"`
		Size        int64             `json:"size"`
		Annotations map[string]string `json:"annotations"`
	}
	index := struct {
		SchemaVersion int        `json:"schemaVersion"`
		Manifests     []manifest `json:"manifests"`
	}{SchemaVersion: 2}
	for i, ref := range refs {
		index.Manifests = append(index.Manifests, manifest{
			MediaType: "application/vnd.oci.image.manifest.v1+json",
			Digest:    fmt.Sprintf("sha256:%064x", i+1),
			Size:      int64(i + 1),
			Annotations: map[string]string{
				ocilayout.RefNameAnnotation: ref,
			},
		})
	}
	data, err := jsonx.Marshal(index)
	if err != nil {
		t.Fatalf("编码 index.json: %v", err)
	}
	writePhaseImagesFile(t, filepath.Join(dir, ocilayout.LayoutFile), `{"imageLayoutVersion":"1.0.0"}`)
	writePhaseImagesFile(t, filepath.Join(dir, "index.json"), string(data))
	complete, err := jsonx.Marshal(artifact.Complete{
		Archive:     "bundle.tar",
		SHA256:      fmt.Sprintf("%064d", 1),
		InstalledAt: time.Unix(0, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("编码 .complete: %v", err)
	}
	writePhaseImagesFile(t, filepath.Join(c.Paths.ArtifactDir(c.Release), artifact.CompleteName), string(complete))
}

// newPhaseImagesFixture 构造测试环境；refs 非空时写出 OCI layout。
func newPhaseImagesFixture(t *testing.T, refs ...string) *phaseImagesFixture {
	t.Helper()
	root := t.TempDir()
	installDir := filepath.Join(root, "usr", "local", "bin")
	cluster := testCluster(t)
	c := testPhaseContext(t, cluster, root, &recordingReporter{})
	fp := newFakeProvider(root, installDir)
	svc := newPhaseServices()
	cmd := &phaseImageCommands{}
	p := &Phase{
		ProviderFactory: func(*phase.Context) (kphaseruntime.Provider, error) { return fp, nil },
		Services:        svc,
		Commands:        cmd,
		ProviderOptions: kphaseruntime.Options{InstallDir: installDir},
	}
	if len(refs) > 0 {
		writeRuntimeImagesLayout(t, c, refs...)
	}
	return &phaseImagesFixture{
		ctx: context.Background(), c: c, fp: fp, svc: svc, p: p, cmd: cmd,
		refs: append([]string(nil), refs...),
	}
}

// run 走一次完整的 Run。
func (f *phaseImagesFixture) run(t *testing.T) {
	t.Helper()
	if err := f.p.Run(f.ctx, f.c); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// check 返回 Check 的收敛结果（错误视为测试失败）。
func (f *phaseImagesFixture) check(t *testing.T) bool {
	t.Helper()
	done, err := f.p.Check(f.ctx, f.c)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return done
}

// TestRuntimeImagesCheckQueriesContainerd 固定：sentinel 命中并不代表镜像还在；
// containerd 查询缺失或失败都必须判为未收敛，不能只信 sentinel。
func TestRuntimeImagesCheckQueriesContainerd(t *testing.T) {
	refs := []string{"registry.k8s.io/coredns/coredns:v1.11.3", "registry.k8s.io/pause:3.10.2"}
	cases := []struct {
		name    string
		breakIt func(*fakeProvider)
	}{
		{
			name: "missing in containerd",
			breakIt: func(fp *fakeProvider) {
				fp.missingImages = []string{refs[0]}
			},
		},
		{
			name: "query failure",
			breakIt: func(fp *fakeProvider) {
				fp.imagesErr = errors.New("ctr images ls failed")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPhaseImagesFixture(t, refs...)
			f.run(t)
			if !f.check(t) {
				t.Fatal("准备完成后 Check 应为 true")
			}
			queries := f.fp.imageQueryCount()
			if queries == 0 {
				t.Fatal("sentinel 命中时 Check 必须查询 containerd")
			}
			if got := f.fp.lastImageQuery(); !equalStrings(got, refs) {
				t.Fatalf("Check 查询的引用 = %v，期望 %v", got, refs)
			}

			tc.breakIt(f.fp)
			if f.check(t) {
				t.Fatal("sentinel 命中但 containerd 查询缺失/失败时 Check 必须为 false")
			}
			if f.fp.imageQueryCount() <= queries {
				t.Error("未收敛判定必须来自 containerd 查询")
			}
		})
	}
}

// TestRuntimeImagesMissingTriggersImportAndSentinelUpdate 固定：containerd 里
// 的镜像缺失（或查询失败）时，Run 要重新 LoadImages 并刷新 sentinel。
func TestRuntimeImagesMissingTriggersImportAndSentinelUpdate(t *testing.T) {
	refs := []string{"registry.k8s.io/coredns/coredns:v1.11.3", "registry.k8s.io/pause:3.10.2"}
	cases := []struct {
		name    string
		breakIt func(*fakeProvider)
		clear   func(*fakeProvider)
	}{
		{
			name: "missing",
			breakIt: func(fp *fakeProvider) {
				fp.missingImages = []string{refs[0]}
			},
			clear: func(fp *fakeProvider) { fp.missingImages = nil },
		},
		{
			name: "query failure",
			breakIt: func(fp *fakeProvider) {
				fp.imagesErr = errors.New("ctr images ls failed")
			},
			clear: func(fp *fakeProvider) { fp.imagesErr = nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPhaseImagesFixture(t, refs...)
			f.run(t)
			if got := f.cmd.importCount(); got != 1 {
				t.Fatalf("首次 Run 的 import 调用 = %d，期望 1", got)
			}
			sentinel := imagesSentinel(f.c)
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(sentinel, old, old); err != nil {
				t.Fatalf("调整 sentinel 时间: %v", err)
			}

			tc.breakIt(f.fp)
			if f.check(t) {
				t.Fatal("containerd 镜像缺失/查询失败时 Check 必须为 false")
			}
			f.run(t)
			if got := f.cmd.importCount(); got != 2 {
				t.Fatalf("缺失后 Run 应重新调用 LoadImages：import 调用 = %d，期望 2", got)
			}
			info, err := os.Stat(sentinel)
			if err != nil {
				t.Fatalf("重新导入后 sentinel: %v", err)
			}
			if !info.ModTime().After(old) {
				t.Fatal("重新导入后 sentinel 应被更新")
			}
			tc.clear(f.fp)
			if !f.check(t) {
				t.Fatal("重新导入且 containerd 中镜像齐全后 Check 应为 true")
			}
		})
	}
}

// TestRuntimeImagesAllPresentSkipsImport 固定：sentinel 命中且 containerd 中
// 所有引用都实际存在时，Check 为 true，Run 跳过 LoadImages。
func TestRuntimeImagesAllPresentSkipsImport(t *testing.T) {
	refs := []string{"registry.k8s.io/coredns/coredns:v1.11.3", "registry.k8s.io/pause:3.10.2"}
	f := newPhaseImagesFixture(t, refs...)
	f.run(t)
	if got := f.cmd.importCount(); got != 1 {
		t.Fatalf("首次 Run 的 import 调用 = %d，期望 1", got)
	}

	queries := f.fp.imageQueryCount()
	if !f.check(t) {
		t.Fatal("镜像全部存在时 Check 应为 true")
	}
	if f.fp.imageQueryCount() <= queries {
		t.Fatal("镜像全部存在时 Check 也必须查询 containerd 后才能判定")
	}

	queries = f.fp.imageQueryCount()
	f.run(t)
	if got := f.cmd.importCount(); got != 1 {
		t.Fatalf("镜像全部存在时 Run 应跳过导入：import 调用 = %d，期望 1", got)
	}
	if f.fp.imageQueryCount() <= queries {
		t.Fatal("Run 的导入收敛判断也必须查询 containerd")
	}
}

// TestRuntimeImagesSentinelRequired 固定：镜像都在但 sentinel 缺失时仍返回
// 未收敛并重新导入，保持 sentinel 与外部事实一起作为收敛条件。
func TestRuntimeImagesSentinelRequired(t *testing.T) {
	refs := []string{"registry.k8s.io/coredns/coredns:v1.11.3", "registry.k8s.io/pause:3.10.2"}
	f := newPhaseImagesFixture(t, refs...)
	f.run(t)
	if err := os.Remove(imagesSentinel(f.c)); err != nil {
		t.Fatalf("删除 sentinel: %v", err)
	}
	queries := f.fp.imageQueryCount()
	if f.check(t) {
		t.Fatal("sentinel 缺失时 Check 必须为 false")
	}
	if f.fp.imageQueryCount() != queries {
		t.Error("sentinel 未命中时无需查询 containerd")
	}
	f.run(t)
	if got := f.cmd.importCount(); got != 2 {
		t.Fatalf("sentinel 缺失后 Run 应重新导入：import 调用 = %d，期望 2", got)
	}
	if !f.check(t) {
		t.Fatal("重新导入后 Check 应为 true")
	}
}

// TestRuntimeImagesNoLayoutNeedsNoQuery 固定：没有 OCI layout 视为无需导入，
// 不发 containerd 查询也不写 sentinel。
func TestRuntimeImagesNoLayoutNeedsNoQuery(t *testing.T) {
	f := newPhaseImagesFixture(t)
	f.run(t)
	if !f.check(t) {
		t.Fatal("没有 OCI layout 时 Check 应为 true")
	}
	if got := f.fp.imageQueryCount(); got != 0 {
		t.Errorf("没有 OCI layout 时不应查询 containerd，实际查询 %d 次", got)
	}
	if got := f.cmd.importCount(); got != 0 {
		t.Errorf("没有 OCI layout 时不应导入，实际 import %d 次", got)
	}
	if _, err := os.Stat(imagesSentinel(f.c)); !os.IsNotExist(err) {
		t.Errorf("没有 OCI layout 时不应写 sentinel: %v", err)
	}
}
