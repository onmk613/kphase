package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
)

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
