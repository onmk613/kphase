package bundle

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/cli/options"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/material"
	"github.com/onmk613/kphase/internal/pack"
	"github.com/onmk613/kphase/internal/util/fsutil"
	"github.com/onmk613/kphase/internal/util/output"
)

// testArchive 造一个可 load 的归档，并同时写出 pack 会生成的 .sha256 sidecar。
func testArchive(t *testing.T, dir string) (string, string) {
	t.Helper()
	archive, rel := testArchiveNoSidecar(t, dir)
	writeSidecar(t, archive, sha256Of(t, archive))
	return archive, rel
}

// captureWarnings 让 reporter 的输出进入返回的缓冲区（cobra 的 out 缓冲不包含
// reporter 写的内容）。
func captureWarnings(opts *options.GlobalOptions) *bytes.Buffer {
	buf := &bytes.Buffer{}
	opts.Reporter = output.NewConsole()
	opts.Reporter.Out = buf
	opts.Reporter.Err = buf
	return buf
}

func sha256Of(t *testing.T, p string) string {
	t.Helper()
	sum, err := fsutil.SHA256File(p)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func writeSidecar(t *testing.T, archive, sum string) {
	t.Helper()
	body := strings.TrimPrefix(sum, "sha256:") + "  " + filepath.Base(archive) + "\n"
	if err := os.WriteFile(archive+".sha256", []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testArchiveNoSidecar 造一个只有归档、没有 .sha256 的物料包（测试默认拒绝）。
func testArchiveNoSidecar(t *testing.T, dir string) (string, string) {
	t.Helper()
	def := bom.MustLoad()
	key, kerr := material.KeyForNode(def)
	if kerr != nil {
		t.Fatal(kerr)
	}
	rel := def.Release
	root := t.TempDir()
	files := []artifact.FileEntry{}
	for _, f := range []struct {
		rel, body string
		mode      os.FileMode
	}{
		{"bin/k8s/kubelet", "kubelet", 0o755},
	} {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), f.mode); err != nil {
			t.Fatal(err)
		}
		files = append(files, artifact.FileEntry{
			Path: f.rel, SHA256: fsutil.SHA256Bytes([]byte(f.body)),
			Size: int64(len(f.body)), Mode: "0755",
			Component: "kubelet", Category: "k8s",
		})
	}
	meta := &artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       rel,
		MaterialKey:   key,
		Kubernetes:    def.Kubernetes,
		Arch:          runtime.GOARCH,
		OS:            "linux",
		Created:       time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC),
		Builder:       "test",
		Components: []artifact.ComponentEntry{
			{
				Name:     "kubelet",
				Category: "k8s",
				Version:  bom.MustLoad().ComponentVersion("kubelet"),
			},
			{
				Name:     "coredns",
				Category: "addon",
				Version:  bom.MustLoad().ComponentVersion("coredns"),
			},
		},
		Images: []artifact.ImageEntry{{
			Component: "coredns",
			Reference: "registry.k8s.io/coredns/coredns:" + bom.MustLoad().ComponentVersion("coredns"),
		}},
		Files: files,
	}
	// 声明了镜像就必须带上 OCI layout：verify 会交叉检查 meta.Images。
	imageRef := meta.Images[0].Reference
	indexJSON := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` +
		strings.Repeat("0", 64) + `","size":1,"platform":{"os":"linux","architecture":"` + runtime.GOARCH +
		`"},"annotations":{"org.opencontainers.image.ref.name":"` + imageRef + `"}}]}`
	for _, f := range []struct{ rel, body string }{
		{artifact.DirImages + "/oci-layout", `{"imageLayoutVersion":"1.0.0"}`},
		{artifact.DirImages + "/index.json", indexJSON},
	} {
		p := filepath.Join(root, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, artifact.FileEntry{
			Path: f.rel, SHA256: fsutil.SHA256Bytes([]byte(f.body)),
			Size: int64(len(f.body)), Mode: "0644",
		})
	}
	meta.Files = files
	out := filepath.Join(dir, artifact.ArchiveName(key, "linux", runtime.GOARCH, false))
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := artifact.WriteArchive(f, meta, root); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return out, key
}

func run(t *testing.T, opts *options.GlobalOptions, args ...string) (string, error) {
	t.Helper()
	cmd := New(opts)
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return buf.String(), err
}

func TestLoadAndVerify(t *testing.T) {
	root := t.TempDir()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: root}
	archive, rel := testArchive(t, t.TempDir())
	out, err := run(t, opts, "load", archive, "--no-arch")
	if err != nil {
		t.Fatalf("load: %v\n%s", err, out)
	}
	out, err = run(t, opts, "load", archive, "--check", "--no-arch")
	if err != nil {
		t.Fatalf("load --check: %v\n%s", err, out)
	}
	out, err = run(t, opts, "list", archive)
	if err != nil {
		t.Fatalf("list archive: %v\n%s", err, out)
	}
	for _, want := range []string{"kubelet", "coredns", "registry.k8s.io/coredns", "linux/" + runtime.GOARCH} {
		if !strings.Contains(out, want) {
			t.Fatalf("list archive 输出缺少 %q：\n%s", want, out)
		}
	}
	out, err = run(t, opts, "verify", "--release", rel, "--no-arch")
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	out, err = run(t, opts, "list", "--arch", runtime.GOARCH)
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if !bytes.Contains([]byte(out), []byte(rel)) {
		t.Fatalf("list output missing release:\n%s", out)
	}
}

func TestLoadDryRunDoesNotWrite(t *testing.T) {
	root := t.TempDir()
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: root}
	archive, rel := testArchive(t, t.TempDir())

	out, err := run(t, opts, "load", "--dry-run", archive, "--no-arch")
	if err != nil {
		t.Fatalf("load --dry-run: %v\n%s", err, out)
	}
	if !strings.Contains(out, rel) {
		t.Fatalf("dry-run output missing release:\n%s", out)
	}
	if !strings.Contains(out, "dry-run") {
		t.Fatalf("dry-run output missing mode:\n%s", out)
	}
	if _, statErr := os.Stat(filepath.Join(opts.Paths().Artifacts(), rel)); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run 不应写物料库，stat err = %v", statErr)
	}
}

// TestPackOptionsForwarded 守住 pack 的常用开关确实传给 internal/pack。
func runPackWith(t *testing.T, opts *options.GlobalOptions, runFn func(context.Context, pack.Options) ([]pack.Result, error), args ...string) (string, error) {
	t.Helper()
	cmd := newPackCmdWith(opts, runFn)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return buf.String(), err
}

func TestPackOptionsForwarded(t *testing.T) {
	var got pack.Options
	fake := func(_ context.Context, o pack.Options) ([]pack.Result, error) {
		got = o
		return nil, nil
	}
	opts := options.Default()
	opts.Reporter = nil
	opts.BasePaths = constants.Paths{Root: t.TempDir()}

	runPack := func(args ...string) {
		t.Helper()
		base := []string{"--out-dir", t.TempDir(), "--cache-dir", t.TempDir()}
		if _, err := runPackWith(t, opts, fake, append(base, args...)...); err != nil {
			t.Fatalf("pack %v: %v", args, err)
		}
	}

	runPack()
	if got.IncludeImages {
		t.Fatal("未传 --images 时不应包含镜像")
	}
	if !got.FetchImages {
		t.Fatal("--fetch-images 默认应为 true（仅在 --images 时生效）")
	}
	if got.Refresh {
		t.Fatal("--refresh 默认应为 false")
	}

	runPack("--images", "--refresh")
	if !got.IncludeImages {
		t.Fatal("传 --images 时应包含镜像")
	}
	if !got.Refresh {
		t.Fatal("传 --refresh 时应要求刷新组件缓存")
	}

	runPack("--images", "--fetch-images=false")
	if got.FetchImages {
		t.Fatal("--fetch-images=false 应关闭镜像拉取")
	}

	runPack("--offline")
	if !got.Offline {
		t.Fatal("传 --offline 时应进入只用缓存模式")
	}
}

func TestPackPrintsLoadAndVerifyHints(t *testing.T) {
	fake := func(_ context.Context, _ pack.Options) ([]pack.Result, error) {
		return []pack.Result{{
			Archive: "/tmp/kphase-test.tar.zst",
			Meta:    &artifact.Meta{Release: bom.MustLoad().Release, Arch: "amd64"},
			SHA256:  "sha256:abc",
			Size:    1,
		}}, nil
	}
	opts := options.Default()
	opts.Reporter = nil
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	out, err := runPackWith(t, opts, fake, "--out-dir", t.TempDir(), "--cache-dir", t.TempDir())
	if err != nil {
		t.Fatalf("pack: %v\n%s", err, out)
	}
	if !strings.Contains(out, "kphase bundle load /tmp/kphase-test.tar.zst") {
		t.Fatalf("pack 输出缺少 load 提示:\n%s", out)
	}
	if !strings.Contains(out, "kphase bundle load /tmp/kphase-test.tar.zst --check") {
		t.Fatalf("pack 输出缺少 verify 提示:\n%s", out)
	}
}

func TestListUsesBOM(t *testing.T) {
	dir := t.TempDir()
	bomPath := filepath.Join(dir, "bom.yaml")
	if err := os.WriteFile(bomPath, []byte(`release: v1.37.1-kp.1
kubernetes: v1.37.1
arch: [amd64]
components:
  coredns:
    version: v1.14.6
    category: addon
    image: registry.example/coredns:v1.14.6
`), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Reporter = nil
	out, err := run(t, opts, "list", "--bom", bomPath)
	if err != nil {
		t.Fatalf("list --bom: %v\n%s", err, out)
	}
	for _, want := range []string{"coredns", "v1.14.6", "registry.example/coredns:v1.14.6", "linux/amd64"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list 输出缺少 %q：\n%s", want, out)
		}
	}
}

func TestLoadMissingArchiveSuggestsPack(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	_, err := run(t, opts, "load", filepath.Join(t.TempDir(), "missing.tar.zst"))
	if err == nil || !strings.Contains(err.Error(), "bundle pack") {
		t.Fatalf("缺失归档的错误应提示 pack，实际 err=%v", err)
	}
}

func TestBundleCommandSet(t *testing.T) {
	cmd := New(options.Default())
	got := make([]string, 0, len(cmd.Commands()))
	for _, c := range cmd.Commands() {
		got = append(got, c.Name())
	}
	slices.Sort(got)
	want := []string{"list", "load", "pack", "verify"}
	if !slices.Equal(got, want) {
		t.Fatalf("bundle 子命令 = %v，期望 %v", got, want)
	}
}

// TestDataDirRelocatesKphaseRoot 固定全局 --data-dir：物料库落在自定义目录，
// 而不是默认 /usr/local/kphase。
func TestDataDirRelocatesKphaseRoot(t *testing.T) {
	dataDir := t.TempDir()
	opts := options.Default()
	opts.DataDir = dataDir
	opts.Reporter = nil
	archive, rel := testArchive(t, t.TempDir())
	if out, err := run(t, opts, "load", archive, "--no-arch"); err != nil {
		t.Fatalf("load: %v\n%s", err, out)
	}
	metaPath := filepath.Join(artifact.MaterialDir(filepath.Join(dataDir, "artifacts"), rel, "linux", runtime.GOARCH, true), "meta.json")
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("--data-dir 下缺少物料 meta: %v", err)
	}
}

// TestPackRejectsNonLinuxArch 锁定 --os 删除后的约束：目标 OS 只能是 linux，
// 非 linux 的 --arch 前缀必须在打包前被拒绝，而不是静默按 linux 打包。
func TestPackRejectsNonLinuxArch(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	out, err := run(t, opts, "pack", "--arch", "windows/amd64", "--offline", "--out-dir", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "only linux is supported") {
		t.Fatalf("非 linux 目标必须被拒绝，got err=%v out=%s", err, out)
	}
}

// TestLoadRejectsMissingDigest：没有 --sha256 也没有 sidecar 时默认拒绝，
// 错误信息要给出两条出路；--allow-unverified 显式放行并告警。
func TestLoadRejectsMissingDigest(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, rel := testArchiveNoSidecar(t, t.TempDir())

	out, err := run(t, opts, "load", archive, "--no-arch")
	if err == nil {
		t.Fatalf("无摘要的归档必须被拒绝:\n%s", out)
	}
	for _, want := range []string{"--sha256", ".sha256", "--allow-unverified"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息应提到 %s: %v", want, err)
		}
	}
	if _, statErr := os.Stat(filepath.Join(opts.Paths().Artifacts(), rel)); !os.IsNotExist(statErr) {
		t.Fatalf("被拒绝时不应写物料库: %v", statErr)
	}

	// dry-run 同样拒绝。
	if _, err := run(t, opts, "load", "--dry-run", archive, "--no-arch"); err == nil {
		t.Fatal("dry-run 下无摘要也应拒绝")
	}

	warns := captureWarnings(opts)
	out, err = run(t, opts, "load", archive, "--no-arch", "--allow-unverified")
	if err != nil {
		t.Fatalf("--allow-unverified 应放行: %v\n%s", err, out)
	}
	if !strings.Contains(warns.String(), "allow-unverified") {
		t.Fatalf("放行时应告警:\n%s", warns.String())
	}
	opts = options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	// 显式 --sha256 也可以放行（不需要 --allow-unverified）。
	archive2, rel2 := testArchiveNoSidecar(t, t.TempDir())
	if _, err := run(t, opts, "load", archive2, "--no-arch", "--sha256", sha256Of(t, archive2)); err != nil {
		t.Fatalf("--sha256 应放行: %v", err)
	}
	if _, err := os.Stat(filepath.Join(artifact.MaterialDir(opts.Paths().Artifacts(), rel2, "linux", runtime.GOARCH, true), "meta.json")); err != nil {
		t.Fatalf("load 后缺少 meta: %v", err)
	}
}

// TestLoadRejectsBadSidecar：sidecar 存在但格式不对必须报错，不能当成"没有"跳过。
func TestLoadRejectsBadSidecar(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, _ := testArchiveNoSidecar(t, t.TempDir())
	if err := os.WriteFile(archive+".sha256", []byte("not-a-sha256  x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, opts, "load", archive, "--no-arch")
	if err == nil || !strings.Contains(err.Error(), ".sha256") {
		t.Fatalf("坏 sidecar 必须报错，got %v", err)
	}
	// --sha256 优先于 sidecar：显式给对摘要即可通过。
	if _, err := run(t, opts, "load", archive, "--no-arch", "--sha256", sha256Of(t, archive)); err != nil {
		t.Fatalf("--sha256 应优先于 sidecar: %v", err)
	}
	// --allow-unverified 对坏 sidecar 也放行（但告警）。
	archive2, _ := testArchiveNoSidecar(t, t.TempDir())
	if err := os.WriteFile(archive2+".sha256", []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warns := captureWarnings(opts)
	if _, err := run(t, opts, "load", archive2, "--no-arch", "--allow-unverified"); err != nil {
		t.Fatalf("--allow-unverified 应放行坏 sidecar: %v", err)
	}
	if !strings.Contains(warns.String(), "allow-unverified") {
		t.Fatalf("放行坏 sidecar 时应告警:\n%s", warns.String())
	}
}

// TestLoadSidecarMismatch：sidecar 与归档内容不符必须拒绝。
func TestLoadSidecarMismatch(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, _ := testArchiveNoSidecar(t, t.TempDir())
	writeSidecar(t, archive, "sha256:"+strings.Repeat("0", 64))
	if _, err := run(t, opts, "load", archive, "--no-arch"); err == nil || !strings.Contains(err.Error(), "want") {
		t.Fatalf("摘要不符必须拒绝，got %v", err)
	}
}

// TestLoadHoldsWriteLock：load 全程持有数据目录写锁，与其它写操作互斥。
func TestLoadHoldsWriteLock(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, _ := testArchive(t, t.TempDir())
	lk, err := opts.LockForWrite()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lk.Close() }()
	if _, err := run(t, opts, "load", archive, "--no-arch"); err == nil || !strings.Contains(err.Error(), "another kphase operation") {
		t.Fatalf("锁被占用时 load 必须失败，got %v", err)
	}
	// dry-run 不需要锁。
	if _, err := run(t, opts, "load", "--dry-run", archive, "--no-arch"); err != nil {
		t.Fatalf("dry-run 不应被锁阻塞: %v", err)
	}
}

// TestLoadCheckAcceptsSHA256：归档校验走 load --check，仍然接受 --sha256；
// verify 只校验物料库，不再接受 --sha256。
func TestLoadCheckAcceptsSHA256(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, rel := testArchive(t, t.TempDir())
	if _, err := run(t, opts, "load", archive, "--no-arch"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, opts, "load", archive, "--check", "--no-arch", "--sha256", sha256Of(t, archive)); err != nil {
		t.Fatalf("load --check --sha256 应通过: %v", err)
	}
	if _, err := run(t, opts, "load", archive, "--check", "--no-arch", "--sha256", "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("load --check 的 --sha256 不匹配必须失败")
	}
	if _, err := run(t, opts, "verify", "--release", rel, "--sha256", sha256Of(t, archive)); err == nil {
		t.Fatal("verify 只校验物料库，--sha256 应报未知 flag")
	}
}

// TestLoadCheckRejectsMissingDigest：load --check 与导入同样默认拒绝无摘要归档；
// --allow-unverified 显式放行并告警。
func TestLoadCheckRejectsMissingDigest(t *testing.T) {
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	archive, _ := testArchiveNoSidecar(t, t.TempDir())
	if _, err := run(t, opts, "load", archive, "--check", "--no-arch"); err == nil {
		t.Fatal("load --check 无摘要必须拒绝")
	}
	warns := captureWarnings(opts)
	if _, err := run(t, opts, "load", archive, "--check", "--no-arch", "--allow-unverified"); err != nil {
		t.Fatalf("--allow-unverified 应放行: %v", err)
	}
	if !strings.Contains(warns.String(), "--allow-unverified") {
		t.Fatalf("应给出跳过摘要校验的告警:\n%s", warns.String())
	}
	// 但坏 sidecar 仍然是错误。
	if err := os.WriteFile(archive+".sha256", []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, opts, "load", archive, "--check", "--no-arch"); err == nil {
		t.Fatal("坏 sidecar 必须报错")
	}
}

// TestPackAllowInsecureDownloadForwarded：--allow-insecure-download 必须传到 internal/pack。
func TestPackAllowInsecureDownloadForwarded(t *testing.T) {
	var got pack.Options
	fake := func(_ context.Context, o pack.Options) ([]pack.Result, error) {
		got = o
		return nil, nil
	}
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	warns := captureWarnings(opts)
	if _, err := runPackWith(t, opts, fake, "--out-dir", t.TempDir(), "--cache-dir", t.TempDir(), "--allow-insecure-download"); err != nil {
		t.Fatalf("pack: %v", err)
	}
	if !got.AllowInsecureDownload {
		t.Fatal("--allow-insecure-download 应传给 pack.Options")
	}
	if !strings.Contains(warns.String(), "allow-insecure-download") {
		t.Fatalf("应给出明文下载告警:\n%s", warns.String())
	}
}
