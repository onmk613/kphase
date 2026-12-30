package hostinit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSystemApplierWritesFiles(t *testing.T) {
	// 真实 Applier 的文件部分在 darwin 上也可用：确认 WriteFile/ReadFile 往返。
	root := t.TempDir()
	a := NewSystemApplier()
	path := filepath.Join(root, "nested", "file.conf")
	if err := a.WriteFile(context.Background(), path, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	data, err := a.ReadFile(context.Background(), path)
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile = %q, err=%v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("权限不正确: %v %v", info.Mode(), err)
	}
	if err := a.RemoveFile(context.Background(), path); err != nil {
		t.Fatalf("RemoveFile: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("文件未删除")
	}
}

// TestRunCommandHonorsContextDeadline 固定 RunCommand 不再叠加自己的超时：
// hook 的超时由 hostinit.runHook 通过 ctx 传入，ctx 结束即返回。
func TestRunCommandHonorsContextDeadline(t *testing.T) {
	a := NewSystemApplier()
	a.Runner = blockingRunner{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.RunCommand(ctx, "sh", "-c", "sleep 10"); err == nil {
		t.Fatal("超时后 RunCommand 必须返回错误")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("RunCommand 没有遵循 ctx 的 deadline，耗时 %s", elapsed)
	}
}

// TestMakeDirConvergesPermissions 固定目录权限收敛：已存在但权限不符的目录会被
// chmod 到计划值（os.MkdirAll 不会改已存在目录的权限）。
func TestMakeDirConvergesPermissions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "pki")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := NewSystemApplier()
	if err := a.MakeDir(context.Background(), dir, 0o700); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("权限未收敛: %v %v", info.Mode().Perm(), err)
	}
	if ok, err := a.ModuleLoaded(context.Background(), ""); ok || err != nil {
		t.Fatalf("空模块名应视为未加载: %v %v", ok, err)
	}
	mode, err := a.FileMode(context.Background(), dir)
	if err != nil || mode != 0o700 {
		t.Fatalf("FileMode = %o, %v", mode, err)
	}
}

// blockingRunner 一直阻塞到 ctx 结束，用于验证命令遵守传入的 deadline。
type blockingRunner struct{}

func (blockingRunner) Run(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
