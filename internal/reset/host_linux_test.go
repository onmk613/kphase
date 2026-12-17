//go:build linux

package reset

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestRealHostFSRefusesUnsafeTargets 固定真实文件系统端口的守卫：系统目录、根目录、
// 相对路径、含 ".." 的路径在 RemoveAll/Unmount 入口就被 safepath 拒绝，
// 不会走到 os.RemoveAll / syscall.Unmount。
func TestRealHostFSRefusesUnsafeTargets(t *testing.T) {
	h := realHostFS{}
	for _, bad := range []string{"", "/", "relative/path", "/etc", "/var/lib", "/etc/kubernetes/.."} {
		if err := h.RemoveAll(context.Background(), bad); err == nil {
			t.Errorf("RemoveAll(%q) 应当报错", bad)
		}
		if err := h.Unmount(context.Background(), bad); err == nil {
			t.Errorf("Unmount(%q) 应当报错", bad)
		}
	}
	// 受管路径放行：在临时目录里真实删除一个深层目录。
	root := t.TempDir()
	target := filepath.Join(root, "etc", "kubernetes", "pki")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.RemoveAll(context.Background(), target); err != nil {
		t.Fatalf("受管路径不应被拒绝：%v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("目录应被删除：%v", err)
	}
}
