package artifact

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/jsonx"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

func writeTestFile(t *testing.T, root, rel, body string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func testMaterial(t *testing.T) (string, *Meta) {
	t.Helper()
	root := t.TempDir()
	files := []FileEntry{}
	for _, f := range []struct {
		rel, body string
		mode      os.FileMode
		component string
		category  string
	}{
		{"bin/k8s/kubelet", "kubelet", 0o755, "kubelet", "k8s"},
	} {
		writeTestFile(t, root, f.rel, f.body, f.mode)
		files = append(files, FileEntry{
			Path: f.rel, SHA256: fsutil.SHA256Bytes([]byte(f.body)),
			Size: int64(len(f.body)), Mode: "0755", Component: f.component, Category: f.category,
		})
	}
	m := &Meta{
		FormatVersion: FormatVersion,
		Release:       bom.MustLoad().Release,
		Kubernetes:    bom.MustLoad().Kubernetes,
		Arch:          runtime.GOARCH,
		OS:            runtime.GOOS,
		Created:       time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC),
		Builder:       "test",
		Files:         files,
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("meta: %v", err)
	}
	return root, m
}

func writeTestArchive(t *testing.T, root string, meta *Meta) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "test.tar.zst")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteArchive(f, meta, root); err != nil {
		_ = f.Close()
		t.Fatalf("WriteArchive: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestArchiveInstallAndVerify(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)

	got, err := ReadMetaFromArchive(archive)
	if err != nil {
		t.Fatalf("ReadMetaFromArchive: %v", err)
	}
	if got.Release != meta.Release || len(got.Files) != len(meta.Files) {
		t.Fatalf("meta mismatch: %+v", got)
	}

	dest := filepath.Join(t.TempDir(), "material")
	installed, err := Install(context.Background(), archive, dest, InstallOptions{})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if installed.Release != meta.Release {
		t.Fatalf("installed release = %s", installed.Release)
	}
	info, err := os.Stat(filepath.Join(dest, "bin/k8s/kubelet"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("kubelet mode = %04o", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dest, CompleteName)); err != nil {
		t.Fatalf("complete marker: %v", err)
	}

	report, err := VerifyDir(dest, VerifyOptions{NoArch: true})
	if err != nil {
		t.Fatalf("VerifyDir: %v", err)
	}
	if !report.OK() {
		t.Fatalf("VerifyDir report: %v", report.Error())
	}

	// testMaterial 的 kubelet 只是文本夹具；架构嗅探由下文专用用例覆盖。
	areport, err := VerifyArchive(context.Background(), archive, VerifyOptions{NoArch: true})
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if !areport.OK() {
		t.Fatalf("VerifyArchive report: %v", areport.Error())
	}
}

// TestVerifyChecksArchitectureForNonExecutableBinEntries 固定 P2-10：
// VerifyArchive 以前从不查架构；VerifyDir 只在 mode 有执行位时查。meta 的
// mode 也是数据，攻击者把二进制声明成 0644 就能绕过架构检查。
func TestVerifyChecksArchitectureForNonExecutableBinEntries(t *testing.T) {
	root, meta := testMaterial(t)
	body := fakeELF(183) // arm64
	writeTestFile(t, root, "bin/k8s/kubelet", string(body), 0o644)
	meta.Files[0].SHA256 = fsutil.SHA256Bytes(body)
	meta.Files[0].Size = int64(len(body))
	meta.Files[0].Mode = "0644"
	meta.OS = "linux"
	meta.Arch = "amd64"
	archive := writeTestArchive(t, root, meta)

	report, err := VerifyArchive(context.Background(), archive, VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if report.OK() || !strings.Contains(strings.Join(report.ArchMismatches, "\n"), "arm64") {
		t.Fatalf("归档 --check 必须发现 arm64 与 amd64 不匹配：%+v", report)
	}

	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	report, err = VerifyDir(dest, VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyDir: %v", err)
	}
	if report.OK() || len(report.ArchMismatches) == 0 {
		t.Fatalf("物料库 verify 不能因 mode=0644 跳过架构检查：%+v", report)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	before := readCompleteMarker(t, dest)
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	after := readCompleteMarker(t, dest)
	if !before.InstalledAt.Equal(after.InstalledAt) {
		t.Fatalf("second install should be a no-op: %v vs %v", before.InstalledAt, after.InstalledAt)
	}
	// 物料目录权限固定 0755：物料不是秘密，非 root 的 list/verify 也要能读。
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("物料目录权限 = %04o，期望 0755", info.Mode().Perm())
	}
}

// TestInstallRepairsDamagedDirectory：目标目录缺了 meta 声明的文件时，幂等判定
// 不能跳过，必须重新解包修复。
func TestInstallRepairsDamagedDirectory(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	kubelet := filepath.Join(dest, "bin", "k8s", "kubelet")
	if err := os.Remove(kubelet); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatalf("损坏目录应被修复: %v", err)
	}
	if _, err := os.Stat(kubelet); err != nil {
		t.Fatalf("重新解包后文件应恢复: %v", err)
	}
	// 大小不对同样算损坏。
	writeTestFile(t, dest, "bin/k8s/kubelet", "truncated-but-longer", 0o755)
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatalf("大小不符应触发重新解包: %v", err)
	}
	body, err := os.ReadFile(kubelet)
	if err != nil || string(body) != "kubelet" {
		t.Fatalf("重新解包后内容应恢复: %q, %v", body, err)
	}
}

// TestInstallUsesArchiveName：.complete 记录的归档名与本次不同时不算命中。
func TestInstallUsesArchiveName(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := readCompleteMarker(t, dest).Archive; got != filepath.Base(archive) {
		t.Fatalf(".complete archive = %q，期望 %q", got, filepath.Base(archive))
	}
	renamed := filepath.Join(t.TempDir(), "renamed.tar.zst")
	if err := copyFile(archive, renamed); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), renamed, dest, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := readCompleteMarker(t, dest).Archive; got != "renamed.tar.zst" {
		t.Fatalf("换名导入后 .complete archive = %q，期望 renamed.tar.zst（说明被幂等跳过）", got)
	}
}

func copyFile(src, dst string) error {
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, body, 0o644)
}

func TestInstallRejectsDigestMismatch(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")
	_, err := Install(context.Background(), archive, dest, InstallOptions{
		ExpectedSHA256: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
	})
	if err == nil {
		t.Fatal("digest mismatch must fail")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("dest should not exist after failure: %v", statErr)
	}
}

// TestInstallWithExpectedDigestRejectsReplacedArchive：目标目录已完整安装、
// 传入的归档文件名也相同，但归档内容已被替换时，不能因为 ExpectedSHA256
// 与 .complete 相同就幂等跳过；必须读出本次归档的实际摘要并报错。
func TestInstallWithExpectedDigestRejectsReplacedArchive(t *testing.T) {
	ctx := context.Background()
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	digest, err := fsutil.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(ctx, archive, dest, InstallOptions{ExpectedSHA256: digest}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	before := readCompleteMarker(t, dest)

	otherRoot, otherMeta := testMaterial(t)
	body := "tampered-kubelet"
	writeTestFile(t, otherRoot, "bin/k8s/kubelet", body, 0o755)
	otherMeta.Files[0].SHA256 = fsutil.SHA256Bytes([]byte(body))
	otherMeta.Files[0].Size = int64(len(body))
	replaced := writeTestArchive(t, otherRoot, otherMeta)
	if filepath.Base(replaced) != filepath.Base(archive) {
		t.Fatalf("测试要求同名归档：%q vs %q", filepath.Base(replaced), filepath.Base(archive))
	}

	_, err = Install(ctx, replaced, dest, InstallOptions{ExpectedSHA256: digest})
	if err == nil {
		t.Fatal("同名归档摘要不符时必须报错，不能按已安装幂等跳过")
	}
	for _, want := range []string{"has sha256", "want", "corrupt or has been replaced"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应沿用摘要不匹配的措辞，缺少 %q：%v", want, err)
		}
	}
	after := readCompleteMarker(t, dest)
	if !after.InstalledAt.Equal(before.InstalledAt) || after.SHA256 != digest {
		t.Errorf("失败后已安装物料不应被改动：before=%+v after=%+v", before, after)
	}
	got, readErr := os.ReadFile(filepath.Join(dest, "bin", "k8s", "kubelet"))
	if readErr != nil || string(got) != "kubelet" {
		t.Errorf("已安装文件应保持原内容：%q, %v", got, readErr)
	}
}

// TestInstallWithExpectedDigestIsIdempotent：实际摘要与期望值一致的同一份
// 归档仍应幂等跳过（不重新解包、不改 .complete 时间）。
func TestInstallWithExpectedDigestIsIdempotent(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	digest, err := fsutil.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "material")
	opts := InstallOptions{ExpectedSHA256: digest}
	if _, err := Install(context.Background(), archive, dest, opts); err != nil {
		t.Fatalf("Install: %v", err)
	}
	before := readCompleteMarker(t, dest)
	if _, err := Install(context.Background(), archive, dest, opts); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	after := readCompleteMarker(t, dest)
	if !after.InstalledAt.Equal(before.InstalledAt) || after.SHA256 != digest {
		t.Fatalf("相同摘要的同一归档应幂等跳过：before=%+v after=%+v", before, after)
	}
}

func TestVerifyArchiveDetectsCorruption(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(raw) / 2; i < len(raw)/2+8 && i < len(raw); i++ {
		raw[i] ^= 0xff
	}
	bad := filepath.Join(t.TempDir(), "bad.tar.zst")
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := VerifyArchive(context.Background(), bad, VerifyOptions{})
	if err == nil && report.OK() {
		t.Fatal("corrupted archive must not verify")
	}
}

// readCompleteMarker 读取 .complete 标记。ReadComplete 已随死代码清理删除，
// 这里按测试需要直接解析，避免为了一个断言在生产包里留一个无人使用的导出函数。
func readCompleteMarker(t *testing.T, dir string) Complete {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, CompleteName))
	if err != nil {
		t.Fatal(err)
	}
	var c Complete
	if err := jsonx.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInstallEnforcesExtractLimits(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")

	if _, err := Install(context.Background(), archive, dest, InstallOptions{MaxBytes: 1}); err == nil {
		t.Fatal("超过 MaxBytes 上限必须失败")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("超限后不应创建目标目录: %v", statErr)
	}

	writeTestFile(t, root, "bin/k8s/kubelet2", "x", 0o755)
	meta.Files = append(meta.Files, FileEntry{
		Path: "bin/k8s/kubelet2", SHA256: fsutil.SHA256Bytes([]byte("x")),
		Size: 1, Mode: "0755", Component: "kubelet", Category: "k8s",
	})
	twoFileArchive := writeTestArchive(t, root, meta)
	if _, err := Install(context.Background(), twoFileArchive, dest, InstallOptions{MaxFiles: 1}); err == nil {
		t.Fatal("超过 MaxFiles 上限必须失败")
	}
}

func TestInstallWritesComputedDigest(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	digest, err := fsutil.SHA256File(archive)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{ExpectedSHA256: digest}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if got := readCompleteMarker(t, dest).SHA256; got != digest {
		t.Fatalf("complete.sha256 = %s, want %s", got, digest)
	}
}

// TestStructuralEntryRules 锁定 VerifyArchive 与解包共用的结构规则。
func TestStructuralEntryRules(t *testing.T) {
	seen := map[string]bool{"bin/k8s/kubelet": true}
	ok := &tar.Header{Name: "bin/k8s/other", Typeflag: tar.TypeReg}
	if err := structuralEntryError(ok, seen); err != nil {
		t.Fatalf("合法条目被拒绝: %v", err)
	}
	cases := map[string]*tar.Header{
		"目录":   {Name: "bin/", Typeflag: tar.TypeDir},
		"软链":   {Name: "bin/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"路径穿越": {Name: "../evil", Typeflag: tar.TypeReg},
		"保留名":  {Name: MetaName, Typeflag: tar.TypeReg},
		"重复":   {Name: "bin/k8s/kubelet", Typeflag: tar.TypeReg},
	}
	for name, hdr := range cases {
		if err := structuralEntryError(hdr, seen); err == nil {
			t.Errorf("%s 条目应被拒绝: %q", name, hdr.Name)
		}
	}
}

// TestInstallReextractsWhenMetaWasTampered 固定：目标目录的 meta.json 被改写后，
// 同一归档重新导入必须重新解包修复，不能凭旧的 .complete 跳过。
func TestInstallReextractsWhenMetaWasTampered(t *testing.T) {
	root, meta := testMaterial(t)
	archive := writeTestArchive(t, root, meta)
	dest := filepath.Join(t.TempDir(), "material")
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	metaPath := filepath.Join(dest, MetaName)
	original, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	// 只改空白：仍是合法 meta，旧实现会把它当成完整安装跳过。
	if err := os.WriteFile(metaPath, append(append([]byte{}, original...), '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), archive, dest, InstallOptions{}); err != nil {
		t.Fatalf("re-Install: %v", err)
	}
	restored, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(original) {
		t.Fatalf("被改写的 meta.json 应通过重新解包恢复")
	}
}
