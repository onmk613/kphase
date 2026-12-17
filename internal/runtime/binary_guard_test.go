package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
)

// TestCopyExecutableFixesModeTo0755 固定：安装后的二进制权限固定 0755，不继承物料的
// 权限位；已安装文件权限不对时视为不一致并重写。
func TestCopyExecutableFixesModeTo0755(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "artifact", "kubelet")
	dst := filepath.Join(dir, "bin", "kubelet")
	for _, p := range []string{src, dst} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 物料带 0700（例如手工解包时丢了 group/other 位）：不能把它带到 /usr/local/bin。
	writeTestFile(t, src, "payload", 0o700)
	if written, err := copyExecutable(src, dst); err != nil || !written {
		t.Fatalf("copyExecutable 首次安装应报告写入：written=%v err=%v", written, err)
	}
	info, err := os.Stat(dst)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("安装后权限 = %v, want 0755 (%v)", info.Mode().Perm(), err)
	}
	// 正常物料（0755）与已安装文件内容、权限都一致：跳过重写。
	if err := os.Chmod(src, 0o755); err != nil {
		t.Fatal(err)
	}
	before := info.ModTime()
	if written, err := copyExecutable(src, dst); err != nil || written {
		t.Fatalf("内容与权限一致时不应重写：written=%v err=%v", written, err)
	}
	if again, _ := os.Stat(dst); !again.ModTime().Equal(before) {
		t.Fatal("内容与权限一致时不应重写文件")
	}
	// 旧版本装成了 0700：sameContent 因权限不同返回 false，重写并收敛到 0755。
	if err := os.Chmod(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if sameContent(src, dst) {
		t.Fatal("权限不同时 sameContent 应为 false")
	}
	if written, err := copyExecutable(src, dst); err != nil || !written {
		t.Fatalf("权限漂移应触发重写：written=%v err=%v", written, err)
	}
	if info, _ := os.Stat(dst); info.Mode().Perm() != 0o755 {
		t.Fatalf("权限未收敛到 0755: %v", info.Mode().Perm())
	}
	// 目标是软链：即使内容相同也必须替换成真实文件。
	link := filepath.Join(dir, "bin", "kubelet-link")
	if err := os.Symlink(dst, link); err != nil {
		t.Fatal(err)
	}
	if written, err := copyExecutable(src, link); err != nil || !written {
		t.Fatalf("软链目标即使内容相同也应被替换：written=%v err=%v", written, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("软链应被替换为真实文件：%v %v", info.Mode(), err)
	}
}

// TestMissingCNIPluginsRejectsSymlinks 固定 CNI 插件判据与 checkBinary 一致：
// 软链、目录、无执行位都算缺失。
func TestMissingCNIPluginsRejectsSymlinks(t *testing.T) {
	paths := constants.Paths{Root: t.TempDir()}
	b := &bom.BOM{Components: map[string]bom.Component{"cni-plugins": {Binaries: []string{"bridge", "vlan", "portmap", "tuning"}}}}
	dir := paths.CNIBin()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "bridge"), "x", 0o755)
	writeTestFile(t, filepath.Join(dir, "portmap"), "x", 0o644) // 无执行位
	if err := os.Mkdir(filepath.Join(dir, "vlan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "bridge"), filepath.Join(dir, "tuning")); err != nil {
		t.Fatal(err)
	}
	missing := MissingCNIPlugins(paths, b)
	if len(missing) != 3 {
		t.Fatalf("缺失插件 = %v，期望 [portmap tuning vlan]", missing)
	}
}

// TestCTRImageImporterPassesAddress 固定 ctr 调用带上 --address（空值不传）。
func TestCTRImageImporterPassesAddress(t *testing.T) {
	// 在非 linux 平台 execx 拒绝执行，这里只验证参数拼装：通过错误文本里的命令行。
	// 真正的执行在 linux 节点上；参数拼装逻辑与 execx 无关。
	imp := CTRImageImporter{Address: "unix:///run/containerd/containerd.sock"}
	if got := imp.ctrArgs("k8s.io", "x.tar"); got[0] != "--address" || got[1] != "/run/containerd/containerd.sock" || got[2] != "-n" || got[6] != "x.tar" || len(got) != 7 {
		t.Fatalf("ctrArgs = %v", got)
	}
	if got := (CTRImageImporter{}).ctrArgs("", "x.tar"); got[0] != "-n" || got[1] != "k8s.io" || got[4] != "x.tar" || len(got) != 5 {
		t.Fatalf("空 socket 不应传 --address，namespace 默认 k8s.io：%v", got)
	}
}
