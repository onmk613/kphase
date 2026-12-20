package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// TestMissingCNIPlugins 缺失或不可执行都算未就绪。
func TestMissingCNIPlugins(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	stageRuntimeArtifacts(t, root)
	opts := containerdOptions(root, newFakeServices(DefaultServiceName), &fakeRunner{})
	if err := installCNIPlugins(opts); err != nil {
		t.Fatalf("installCNIPlugins: %v", err)
	}
	if got := MissingCNIPlugins(paths, bom.MustLoad()); len(got) != 0 {
		t.Fatalf("安装后不应缺少 CNI 插件，实际 %v", got)
	}

	bridge := filepath.Join(paths.CNIBin(), "bridge")
	if err := os.Remove(bridge); err != nil {
		t.Fatal(err)
	}
	if got := MissingCNIPlugins(paths, bom.MustLoad()); len(got) != 1 || got[0] != "bridge" {
		t.Errorf("删除 bridge 后缺失列表 = %v，期望 [bridge]", got)
	}

	if err := os.WriteFile(bridge, []byte("not-executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := MissingCNIPlugins(paths, bom.MustLoad()); len(got) != 1 || got[0] != "bridge" {
		t.Errorf("不可执行的 bridge 应计为缺失，实际 %v", got)
	}

	if got := MissingCNIPlugins(paths, nil); len(got) != 0 {
		t.Errorf("BOM 为空时不应判定，实际 %v", got)
	}
}

// TestInstallCNIPluginsVerifiesMetaHash 固定 P2-10：CNI 插件与 kubelet/
// containerd 一样，复制前必须按 meta 校验来源摘要；不能因为“文件存在且可
// 执行”就直接把被替换的插件装进 /opt/cni/bin。
func TestInstallCNIPluginsVerifiesMetaHash(t *testing.T) {
	root := t.TempDir()
	stageRuntimeArtifacts(t, root)
	opts := containerdOptions(root, newFakeServices(DefaultServiceName), &fakeRunner{})
	name := CNIPlugins(opts.BOM)[0]
	pluginPath := filepath.Join(artifactDir(root), "bin", "cni", name)
	body, err := os.ReadFile(pluginPath)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := bom.ParseRelease(opts.Release)
	if err != nil {
		t.Fatal(err)
	}
	meta := &artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       opts.Release,
		Kubernetes:    rel.Kubernetes,
		Arch:          "amd64",
		OS:            "linux",
		Files: []artifact.FileEntry{{
			Path: "bin/cni/" + name, SHA256: fsutil.SHA256Bytes(body), Size: int64(len(body)),
			Mode: "0755", Component: "cni-plugins", Category: bom.CategoryCNI,
		}},
	}
	raw, err := artifact.MarshalMeta(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir(root), artifact.MetaName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pluginPath, []byte("tampered plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = installCNIPlugins(opts)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "does not match") {
		t.Fatalf("被替换的 CNI 插件必须按 meta 摘要拒绝，got %v", err)
	}
}

// TestInstalledBinaryDriftDetectsTampering 固定 P2-4 runtime 部分：已安装
// 的 containerd/runc/CNI 插件内容或权限被替换后，必须进入 drift 而不是
// 继续被 Check 视为已就绪。
func TestInstalledBinaryDriftDetectsTampering(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	stageRuntimeArtifacts(t, root)
	opts := containerdOptions(root, newFakeServices(), &fakeRunner{})
	prov := newTestContainerdProvider(t, opts)
	if err := prov.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	b := bom.MustLoad()
	if got := InstalledBinaryDrift(paths, opts.InstallDir, b, testRelease); len(got) != 0 {
		t.Fatalf("刚安装完不应有漂移：%v", got)
	}
	runtimePath := filepath.Join(opts.InstallDir, "containerd")
	if err := os.WriteFile(runtimePath, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := InstalledBinaryDrift(paths, opts.InstallDir, b, testRelease)
	if !slices.Contains(got, "containerd") {
		t.Fatalf("containerd 被替换后必须报告漂移：%v", got)
	}
	bridge := filepath.Join(paths.CNIBin(), "bridge")
	if err := os.Chmod(bridge, 0o644); err != nil {
		t.Fatal(err)
	}
	got = InstalledBinaryDrift(paths, opts.InstallDir, b, testRelease)
	if !slices.Contains(got, "bridge") {
		t.Fatalf("CNI 插件权限漂移必须报告：%v", got)
	}
}
