package bininstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/artifact"
	"github.com/onmk613/kphase/internal/util/fsutil"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// TestInstallContract 固定共享安装的权限与幂等契约：目标权限必须是 0755，
// 内容或权限不同才重写，软链目标必须替换成真实文件。
func TestInstallContract(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "artifact", "kubelet")
	dst := filepath.Join(dir, "bin", "kubelet")
	writeFile(t, src, "payload", 0o700)
	ref := artifact.BinaryRef{Path: src}

	// 物料带 0700：不能把物料的权限位带到安装目录。
	if written, err := Install(ref, dst); err != nil || !written {
		t.Fatalf("首次安装应报告写入：written=%v err=%v", written, err)
	}
	info, err := os.Stat(dst)
	if err != nil || info.Mode().Perm() != Mode {
		t.Fatalf("安装后权限 = %v, want %v (%v)", info.Mode().Perm(), Mode, err)
	}

	// 内容与权限都一致时是 no-op（不更新 mtime）。
	if err := os.Chmod(src, Mode); err != nil {
		t.Fatal(err)
	}
	before := info.ModTime()
	if written, err := Install(ref, dst); err != nil || written {
		t.Fatalf("内容与权限一致时不应重写：written=%v err=%v", written, err)
	}
	if again, _ := os.Stat(dst); !again.ModTime().Equal(before) {
		t.Fatal("内容与权限一致时不应重写文件")
	}

	// 旧版本装成了 0700：权限漂移必须重写并收敛到 0755。
	if err := os.Chmod(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if Matches(src, dst) {
		t.Fatal("权限不同时 Matches 应为 false")
	}
	if written, err := Install(ref, dst); err != nil || !written {
		t.Fatalf("权限漂移应触发重写：written=%v err=%v", written, err)
	}
	if info, _ := os.Stat(dst); info.Mode().Perm() != Mode {
		t.Fatalf("权限未收敛到 %v: %v", Mode, info.Mode().Perm())
	}

	// 内容漂移（大小相同也算）必须重写。
	writeFile(t, dst, "PAYLOAD", Mode)
	if Matches(src, dst) {
		t.Fatal("内容不同时 Matches 应为 false")
	}
	if written, err := Install(ref, dst); err != nil || !written {
		t.Fatalf("内容漂移应触发重写：written=%v err=%v", written, err)
	}

	// 目标是软链：即使内容相同也必须替换成真实文件。
	link := filepath.Join(dir, "bin", "kubelet-link")
	if err := os.Symlink(dst, link); err != nil {
		t.Fatal(err)
	}
	if Matches(src, link) {
		t.Fatal("目标是软链时 Matches 应为 false")
	}
	if written, err := Install(ref, link); err != nil || !written {
		t.Fatalf("软链目标即使内容相同也应被替换：written=%v err=%v", written, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("软链应被替换为真实文件：%v %v", info.Mode(), err)
	}
}

// TestInstallVerifiesSource 固定源文件校验：非普通文件与摘要不符都拒绝，
// 且不得写出目标；源文件为指向普通文件的软链沿用 artifact 的 Stat 口径。
func TestInstallVerifiesSource(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")

	if _, err := Install(artifact.BinaryRef{Path: filepath.Join(dir, "missing")}, dst); err == nil || !strings.Contains(err.Error(), "failed to read artifact") {
		t.Fatalf("缺失源文件应报错，got %v", err)
	}
	if _, err := Install(artifact.BinaryRef{Path: dir}, dst); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("目录源文件应报错，got %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("源文件校验失败时不应写出目标: %v", err)
	}

	writeFile(t, src, "good", 0o755)
	bad := artifact.BinaryRef{Path: src, SHA256: fsutil.SHA256Bytes([]byte("other"))}
	if _, err := Install(bad, dst); err == nil || !strings.Contains(err.Error(), "do not match the meta record") {
		t.Fatalf("摘要不符必须 fail-closed，got %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("摘要校验失败时不应写出目标: %v", err)
	}

	// 源文件是软链但指向普通文件：Locate/Verify 的 Stat 口径允许，安装其内容。
	link := filepath.Join(dir, "src-link")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	ref := artifact.BinaryRef{Path: link, SHA256: fsutil.SHA256Bytes([]byte("good"))}
	if written, err := Install(ref, dst); err != nil || !written {
		t.Fatalf("软链源文件应按目标内容安装：written=%v err=%v", written, err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "good" {
		t.Fatalf("安装内容 = %q", data)
	}
}

// TestMatches 固定“已安装是否合格”的判据：普通文件、0755、内容一致。
func TestMatches(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	writeFile(t, src, "payload", 0o755)

	if Matches(src, filepath.Join(dir, "missing")) {
		t.Fatal("缺失的目标不能算匹配")
	}
	good := filepath.Join(dir, "good")
	writeFile(t, good, "payload", 0o755)
	if !Matches(src, good) {
		t.Fatal("内容与权限一致应匹配")
	}
	for _, mode := range []os.FileMode{0o644, 0o700, 0o777} {
		if err := os.Chmod(good, mode); err != nil {
			t.Fatal(err)
		}
		if Matches(src, good) {
			t.Fatalf("目标权限 %04o 不能算匹配", mode)
		}
	}
	if err := os.Chmod(good, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if Matches(src, link) {
		t.Fatal("软链目标不能算匹配")
	}
	other := filepath.Join(dir, "other")
	writeFile(t, other, "PAYLOAD", 0o755)
	if Matches(src, other) {
		t.Fatal("内容不同不能算匹配")
	}
	if Matches(filepath.Join(dir, "no-src"), good) {
		t.Fatal("源文件缺失不能算匹配")
	}
}

// TestLocate 固定物料定位与校验的共享语义。
func TestLocate(t *testing.T) {
	root := t.TempDir()
	bin := Binary{Name: "containerd", Component: "containerd", Category: "runtime"}
	body := "containerd-binary"
	writeFile(t, filepath.Join(root, "bin", "runtime", "containerd"), body, 0o755)

	// 没有 meta：回退 BOM 类别路径，摘要为空。
	ref, err := Locate(root, nil, bin)
	if err != nil {
		t.Fatalf("Locate: %v", err)
	}
	if !strings.HasSuffix(ref.Path, filepath.Join("bin", "runtime", "containerd")) || ref.SHA256 != "" {
		t.Fatalf("无 meta 定位结果 = %+v", ref)
	}

	// 有 meta：返回记录的摘要并校验通过。
	meta := &artifact.Meta{Files: []artifact.FileEntry{{
		Path:      "bin/runtime/containerd",
		SHA256:    fsutil.SHA256Bytes([]byte(body)),
		Size:      int64(len(body)),
		Mode:      "0755",
		Component: "containerd",
		Category:  "runtime",
	}}}
	ref, err = Locate(root, meta, bin)
	if err != nil {
		t.Fatalf("Locate with meta: %v", err)
	}
	if ref.SHA256 != fsutil.SHA256Bytes([]byte(body)) {
		t.Fatalf("摘要 = %q", ref.SHA256)
	}

	// 源内容与 meta 摘要不符：StageVerify。
	tampered := &artifact.Meta{Files: []artifact.FileEntry{{
		Path: "bin/runtime/containerd", SHA256: fsutil.SHA256Bytes([]byte("original")),
		Component: "containerd", Category: "runtime",
	}}}
	_, err = Locate(root, tampered, bin)
	var locateErr *LocateError
	if !errors.As(err, &locateErr) || locateErr.Stage != StageVerify {
		t.Fatalf("摘要不符应为 StageVerify，got %v", err)
	}
	if !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("错误应保留 artifact 的摘要不符语境: %v", err)
	}
	if !errors.Is(err, locateErr) {
		t.Fatal("LocateError 应可被 errors.Is 识别")
	}

	// 物料缺失：StageLocate。
	_, err = Locate(t.TempDir(), nil, bin)
	if !errors.As(err, &locateErr) || locateErr.Stage != StageLocate {
		t.Fatalf("缺失应为 StageLocate，got %v", err)
	}

	// 源文件是指向普通文件的软链：与 artifact.LocateBinary 一致，按目标内容定位。
	symlinkRoot := t.TempDir()
	target := filepath.Join(symlinkRoot, "real")
	writeFile(t, target, body, 0o755)
	linkRoot := filepath.Join(symlinkRoot, "bundle")
	if err := os.MkdirAll(filepath.Join(linkRoot, "bin", "runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linkRoot, "bin", "runtime", "containerd")); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(linkRoot, nil, bin); err != nil {
		t.Fatalf("软链源文件应沿用 artifact 的定位口径: %v", err)
	}

	// 源文件不是普通文件：定位阶段就拒绝。
	dirRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dirRoot, "bin", "runtime", "containerd"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = Locate(dirRoot, nil, bin)
	if !errors.As(err, &locateErr) || locateErr.Stage != StageLocate {
		t.Fatalf("非普通文件应在定位阶段被拒绝，got %v", err)
	}
}
