package bininstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

// artifactFixture 把一个组件二进制写入已导入的物料树。
func artifactFixture(t *testing.T, paths constants.Paths, release, rel, content string) string {
	t.Helper()
	p := filepath.Join(paths.ArtifactDir(release), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// metaFixture 写入描述单个二进制的最小 meta.json。
func metaFixture(t *testing.T, paths constants.Paths, release, bundlePath, component, category, content string) {
	t.Helper()
	rel, err := bom.ParseRelease(release)
	if err != nil {
		t.Fatal(err)
	}
	m := artifact.Meta{
		FormatVersion: artifact.FormatVersion,
		Release:       release,
		Kubernetes:    rel.Kubernetes,
		Arch:          "amd64",
		OS:            "linux",
		Files: []artifact.FileEntry{
			{
				Path:      bundlePath,
				SHA256:    fsutil.SHA256Bytes([]byte(content)),
				Size:      int64(len(content)),
				Mode:      "0755",
				Component: component,
				Category:  category,
			},
		},
	}
	data, err := jsonx.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.ArtifactDir(release), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.ArtifactDir(release), artifact.MetaName), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallCopiesBinaryDirectlyAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	release := bom.MustLoad().Release
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "kubelet-binary-1.31.4")
	inst := &ComponentInstaller{Paths: paths, Release: release, BOM: bom.MustLoad()}

	dir, changed, err := inst.Install(context.Background(), constants.ComponentKubelet)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	// 首次安装真的复制了文件：调用方据此决定是否重启组件。
	if !changed {
		t.Fatal("首次安装必须报告 changed=true")
	}
	if want := paths.LocalBin(); dir != want {
		t.Fatalf("安装目录 = %s, want %s", dir, want)
	}
	dst := inst.InstallPath("kubelet")
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("目标二进制不存在: %v", err)
	}
	if string(data) != "kubelet-binary-1.31.4" {
		t.Fatalf("目标内容 = %q", data)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("目标权限 = %04o, want 0755", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(paths.Kphase(), "bin")); !os.IsNotExist(err) {
		t.Fatalf("/usr/local/kphase/bin 不应存在: %v", err)
	}
	if ok, err := inst.Verify(context.Background(), constants.ComponentKubelet); err != nil || !ok {
		t.Fatalf("Verify = %v, %v, want true", ok, err)
	}

	before, _ := fsutil.SHA256File(dst)
	_, changed, err = inst.Install(context.Background(), constants.ComponentKubelet)
	if err != nil {
		t.Fatalf("第二次 Install: %v", err)
	}
	after, _ := fsutil.SHA256File(dst)
	if before != after {
		t.Fatal("幂等安装不应改写二进制")
	}
	if changed {
		t.Fatal("内容未变时必须报告 changed=false，否则 repair 会无故重启组件")
	}

	// patch 升级：物料换成新内容，Install 必须报告 changed=true。
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "kubelet-binary-1.31.5")
	_, changed, err = inst.Install(context.Background(), constants.ComponentKubelet)
	if err != nil {
		t.Fatalf("升级 Install: %v", err)
	}
	if !changed {
		t.Fatal("二进制被替换时必须报告 changed=true")
	}
	if data, _ := os.ReadFile(dst); string(data) != "kubelet-binary-1.31.5" {
		t.Fatalf("升级后目标内容 = %q", data)
	}
}

func TestInstallSelectsSource(t *testing.T) {
	release := bom.MustLoad().Release
	cases := []struct {
		name       string
		setup      func(t *testing.T, paths constants.Paths) *ComponentInstaller
		wantErr    []string
		wantSource string
	}{
		{
			name: "BOM 回退路径",
			setup: func(t *testing.T, paths constants.Paths) *ComponentInstaller {
				artifactFixture(t, paths, release, "bin/k8s/kubelet", "bin-bom")
				return &ComponentInstaller{Paths: paths, Release: release}
			},
			wantSource: "bin/k8s/kubelet",
		},
		{
			name: "meta 记录的类别优先",
			setup: func(t *testing.T, paths constants.Paths) *ComponentInstaller {
				// 物料实际放在 bin/custom/ 下；BOM 声明的类别是 k8s。
				artifactFixture(t, paths, release, "bin/custom/kubelet", "bin-manifest")
				metaFixture(t, paths, release, "bin/custom/kubelet", constants.ComponentKubelet, "custom", "bin-manifest")
				return &ComponentInstaller{Paths: paths, Release: release}
			},
			wantSource: "bin/custom/kubelet",
		},
		{
			name: "manifest 哈希不一致",
			setup: func(t *testing.T, paths constants.Paths) *ComponentInstaller {
				artifactFixture(t, paths, release, "bin/k8s/kubelet", "tampered")
				metaFixture(t, paths, release, "bin/k8s/kubelet", constants.ComponentKubelet, "k8s", "original")
				return &ComponentInstaller{Paths: paths, Release: release}
			},
			wantErr: []string{"manifest", "Re-import"},
		},
		{
			name: "物料完全缺失",
			setup: func(_ *testing.T, paths constants.Paths) *ComponentInstaller {
				return &ComponentInstaller{Paths: paths, Release: release}
			},
			wantErr: []string{"bundle load", "bin/k8s/kubelet"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := constants.Paths{Root: t.TempDir()}
			inst := tc.setup(t, paths)
			dir, _, err := inst.Install(context.Background(), constants.ComponentKubelet)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatal("应当报错")
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("错误 %q 缺少 %q", err.Error(), want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "kubelet"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join(paths.ArtifactDir(release), filepath.FromSlash(tc.wantSource)))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("安装内容 = %q, want %q（来自 %s）", got, want, tc.wantSource)
			}
		})
	}
}

func TestInstallFromManifestWithoutComponentUsesBasename(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	release := bom.MustLoad().Release
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "no-component")
	metaFixture(t, paths, release, "bin/k8s/kubelet", "", "k8s", "no-component")
	inst := &ComponentInstaller{Paths: paths, Release: release}
	if _, _, err := inst.Install(context.Background(), constants.ComponentKubelet); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := os.Stat(inst.InstallPath("kubelet")); err != nil {
		t.Fatalf("目标二进制不存在: %v", err)
	}
}

func TestVerifyDetectsDrift(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	release := bom.MustLoad().Release
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "expected")
	inst := &ComponentInstaller{Paths: paths, Release: release}
	if _, _, err := inst.Install(context.Background(), constants.ComponentKubelet); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ok, _ := inst.Verify(ctx, constants.ComponentKubelet); !ok {
		t.Fatal("刚安装完应通过 Verify")
	}
	dst := inst.InstallPath("kubelet")
	if err := os.WriteFile(dst, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, _ := inst.Verify(ctx, constants.ComponentKubelet); ok {
		t.Fatal("二进制被篡改时 Verify 必须返回 false")
	}
	if _, _, err := inst.Install(ctx, constants.ComponentKubelet); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dst, 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, _ := inst.Verify(ctx, constants.ComponentKubelet); ok {
		t.Fatal("权限漂移时 Verify 必须返回 false")
	}
	// 物料缺失时是“需要重装”，不是错误。
	if err := os.Remove(filepath.Join(paths.ArtifactDir(release), "bin/k8s/kubelet")); err != nil {
		t.Fatal(err)
	}
	if ok, err := inst.Verify(ctx, constants.ComponentKubelet); ok || err != nil {
		t.Fatalf("物料缺失时 Verify = %v, %v, want false, nil", ok, err)
	}
}

func TestInstallRejectsUnknownComponentAndMissingMaterialIdentity(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	inst := &ComponentInstaller{Paths: paths, Release: bom.MustLoad().Release}
	if _, _, err := inst.Install(context.Background(), "not-a-component"); err == nil {
		t.Fatal("未知组件必须报错")
	}
	noRelease := &ComponentInstaller{Paths: paths}
	if _, _, err := noRelease.Install(context.Background(), constants.ComponentKubelet); err == nil || !strings.Contains(err.Error(), "MaterialKey") || !strings.Contains(err.Error(), "Release") {
		t.Fatalf("物料身份为空时必须报错并说明 MaterialKey/Release: %v", err)
	}
}

// TestInstalledBinarySurvivesArtifactRemoval 固定"运行不依赖 kphase 物料"：
// 安装后的二进制在 /usr/local/bin，删掉整个 artifacts 目录仍然可执行；
// 只是 Verify 会因为物料缺失返回 false（等待 node repair 重新导入）。
func TestInstalledBinarySurvivesArtifactRemoval(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	release := bom.MustLoad().Release
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "kubelet-binary")
	inst := &ComponentInstaller{Paths: paths, Release: release}
	if _, _, err := inst.Install(context.Background(), constants.ComponentKubelet); err != nil {
		t.Fatal(err)
	}
	target := inst.InstallPath("kubelet")
	if err := os.RemoveAll(paths.ArtifactDir(release)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("删除物料后运行二进制不应消失: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("删除物料后运行二进制不可执行: %04o", info.Mode().Perm())
	}
	if ok, err := inst.Verify(context.Background(), constants.ComponentKubelet); ok || err != nil {
		t.Fatalf("物料缺失时 Verify = %v, %v, want false, nil", ok, err)
	}
}

// TestInstallReplacesSymlink 固定软链处理：/usr/local/bin 里即使已有指向同一内容的
// 软链，也必须替换成真实文件，运行不依赖 /usr/local/kphase/bin。
func TestInstallReplacesSymlink(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	release := bom.MustLoad().Release
	src := artifactFixture(t, paths, release, "bin/k8s/kubelet", "kubelet-binary")
	if err := os.MkdirAll(paths.LocalBin(), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(paths.LocalBin(), "kubelet")
	if err := os.Symlink(src, target); err != nil {
		t.Fatal(err)
	}
	inst := &ComponentInstaller{Paths: paths, Release: release}
	if _, _, err := inst.Install(context.Background(), constants.ComponentKubelet); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("/usr/local/bin/kubelet 仍为软链")
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("权限 = %04o", info.Mode().Perm())
	}
}

// TestInstallRejectsCorruptMeta 固定损坏的 meta 不能静默退化成不校验摘要：
// Install 报可操作的清单损坏错误，Verify 返回 false 而不是 error。
func TestInstallRejectsCorruptMeta(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	release := bom.MustLoad().Release
	artifactFixture(t, paths, release, "bin/k8s/kubelet", "kubelet-binary")
	if err := os.WriteFile(filepath.Join(paths.ArtifactDir(release), artifact.MetaName), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst := &ComponentInstaller{Paths: paths, Release: release}
	if _, _, err := inst.Install(context.Background(), constants.ComponentKubelet); err == nil {
		t.Fatal("损坏的 meta 必须 fail-closed")
	} else if !strings.Contains(err.Error(), "manifest") || !strings.Contains(err.Error(), "Re-import") {
		t.Fatalf("错误应说明清单损坏与修复动作: %v", err)
	}
	if ok, err := inst.Verify(context.Background(), constants.ComponentKubelet); ok || err != nil {
		t.Fatalf("损坏的 meta 时 Verify = %v, %v, want false, nil", ok, err)
	}
}

// TestInstallFailsClearlyWhenArtifactMissing 固定物料缺失时的错误必须告诉操作员
// 缺的是哪个组件、期望目录在哪、该执行什么命令。
func TestInstallFailsClearlyWhenArtifactMissing(t *testing.T) {
	root := t.TempDir()
	paths := constants.Paths{Root: root}
	inst := &ComponentInstaller{
		Paths:   paths,
		Release: bom.MustLoad().Release,
	}
	if _, err := os.Stat(paths.ArtifactDir(inst.Release)); err == nil {
		t.Fatal("前置条件：物料目录不应存在")
	}
	_, _, err := inst.Install(context.Background(), constants.ComponentKubelet)
	if err == nil {
		t.Fatal("物料缺失时必须报错")
	}
	for _, want := range []string{"kubelet", "bundle load", inst.Release} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误信息 %q 缺少 %q（必须告诉操作员怎么做）", err.Error(), want)
		}
	}
	if !errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), filepath.Join("artifacts", inst.Release)) {
		t.Errorf("错误信息应包含期望路径: %v", err)
	}
}

// TestComponentInstallUsesMaterialKeyWithoutRelease 固定“物料身份与 kphase release
// 分离”之后的契约：调用方可以只给 MaterialKey（生产 phase 正是这样做的），
// 不得因为没有 Release 而失败。
func TestComponentInstallUsesMaterialKeyWithoutRelease(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	materialKey := "v1.31.4-kp.1"
	artifactFixture(t, paths, materialKey, "bin/k8s/kubelet", "kubelet-binary")

	// 直接构造：只有 MaterialKey，没有 Release。
	inst := &ComponentInstaller{Paths: paths, MaterialKey: materialKey, BOM: bom.MustLoad()}
	_, changed, err := inst.Install(context.Background(), constants.ComponentKubelet)
	if err != nil {
		t.Fatalf("只设置 MaterialKey 时 Install 必须成功: %v", err)
	}
	if !changed {
		t.Fatal("首次安装必须报告 changed=true")
	}
	if ok, err := inst.Verify(context.Background(), constants.ComponentKubelet); err != nil || !ok {
		t.Fatalf("Verify = %v, %v, want true", ok, err)
	}

	// 便捷函数同样只接收 materialKey（生产 phase 的调用形态）。
	changed, err = InstallComponent(context.Background(), paths, materialKey, bom.MustLoad(), nil, constants.ComponentKubelet)
	if err != nil {
		t.Fatalf("InstallComponent 只设置 MaterialKey 时必须成功: %v", err)
	}
	if changed {
		t.Fatal("内容未变时 InstallComponent 必须报告 changed=false")
	}
}
