package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "kube-apiserver.yaml")
	if err := os.WriteFile(src, []byte("manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "backup")
	dst, err := Backup(src, root, "20260101T000000Z")
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	// 布局保留相对于根目录的路径：备份位置 = root/<ts>/<去掉前导 / 的绝对路径>。
	want := filepath.Join(root, "20260101T000000Z", filepath.FromSlash(strings.TrimPrefix(filepath.ToSlash(src), "/")))
	if dst != want {
		t.Fatalf("dst = %s，期望 %s", dst, want)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "manifest" {
		t.Fatalf("content = %q，期望 manifest", data)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %04o，期望 0600", got)
	}
	if _, err := Backup(dir, root, "x"); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("备份目录应报错，实际 %v", err)
	}
	if _, err := Backup(filepath.Join(dir, "missing"), root, "x"); err == nil {
		t.Fatal("缺失源文件应报错")
	}
}

// TestBackupKeepsRelativeLayout：同名文件（不同目录）必须各自保留，
// 否则回滚时会把一个仓库的凭据写到另一个仓库的路径上。
func TestBackupKeepsRelativeLayout(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "certs.d", "a.example.com", "hosts.toml")
	b := filepath.Join(dir, "certs.d", "b.example.com", "hosts.toml")
	for p, content := range map[string]string{a: "A", b: "B"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(dir, "backup")
	da, err := Backup(a, root, "ts")
	if err != nil {
		t.Fatal(err)
	}
	db, err := Backup(b, root, "ts")
	if err != nil {
		t.Fatal(err)
	}
	if da == db {
		t.Fatalf("两个 hosts.toml 备份到了同一位置 %s", da)
	}
	for p, want := range map[string]string{da: "A", db: "B"} {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s 内容 = %q，期望 %q", p, got, want)
		}
	}
}
