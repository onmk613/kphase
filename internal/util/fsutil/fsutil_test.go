package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileAtomicCreatesParentsAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a", "b", "config.yaml")
	if err := WriteFileAtomic(path, []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("content = %q，期望 hello", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %04o，期望 0600", got)
	}
	// 临时文件必须被 rename 掉，目录里只应留下目标文件。
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.yaml" {
		t.Fatalf("目录里有残留临时文件: %v", entries)
	}
}

func TestWriteFileAtomicOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := WriteFileAtomic(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new"), 0o640); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Fatalf("content = %q，期望 new", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %04o，期望 0640", got)
	}
}

func TestWriteFileAtomicEmptyContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty")
	if err := WriteFileAtomic(path, nil, 0o600); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatalf("size = %d，期望 0", info.Size())
	}
}

// TestWriteFilesAtomic：一组文件全部就绪才提交；任一写失败不触碰目标。
func TestWriteFilesAtomic(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "pki", "apiserver.crt")
	key := filepath.Join(dir, "pki", "apiserver.key")
	if err := WriteFilesAtomic(map[string]FileContent{
		cert: {Data: []byte("CERT"), Mode: 0o644},
		key:  {Data: []byte("KEY"), Mode: 0o600},
	}); err != nil {
		t.Fatalf("WriteFilesAtomic: %v", err)
	}
	for p, want := range map[string]string{cert: "CERT", key: "KEY"} {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q，期望 %q", p, got, want)
		}
	}
	info, _ := os.Stat(key)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %04o，期望 0600", info.Mode().Perm())
	}

	// 第二个条目的目录无法创建（目标是文件）：第一个目标不得被改动。
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target.conf")
	if err := os.WriteFile(target, []byte("OLD"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteFilesAtomic(map[string]FileContent{
		target:                             {Data: []byte("NEW"), Mode: 0o600},
		filepath.Join(blocker, "sub", "x"): {Data: []byte("y"), Mode: 0o600},
	})
	if err == nil {
		t.Fatal("期望失败")
	}
	if got, _ := os.ReadFile(target); string(got) != "OLD" {
		t.Fatalf("失败的批次不应改动目标文件，实际 %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".part") {
			t.Fatalf("残留临时文件 %s", e.Name())
		}
	}
}

// TestWriteFilesAtomicCleansStagedFilesOnCommitFailure 固定 rename 失败时不泄漏
// 尚未提交的 .part 临时文件；已提交的文件保留，并如实返回部分提交错误。
func TestWriteFilesAtomicCleansStagedFilesOnCommitFailure(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "a-first")
	second := filepath.Join(dir, "z-second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteFilesAtomic(map[string]FileContent{
		first:  {Data: []byte("NEW"), Mode: 0o600},
		second: {Data: []byte("NOPE"), Mode: 0o600},
	})
	if err == nil {
		t.Fatal("rename 到非空目录应失败")
	}
	if got, readErr := os.ReadFile(first); readErr != nil || string(got) != "NEW" {
		t.Fatalf("第一个文件应已提交，实际 content=%q err=%v", got, readErr)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), ".part") {
			t.Fatalf("rename 失败后残留临时文件 %s", e.Name())
		}
	}
}

func TestWriteFileIfChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")

	changed, err := WriteFileIfChanged(path, []byte("v1"), 0o600)
	if err != nil || !changed {
		t.Fatalf("首次写入 changed=%v err=%v，期望 true,nil", changed, err)
	}
	changed, err = WriteFileIfChanged(path, []byte("v1"), 0o600)
	if err != nil || changed {
		t.Fatalf("内容/权限相同时 changed=%v err=%v，期望 false,nil", changed, err)
	}
	changed, err = WriteFileIfChanged(path, []byte("v2"), 0o600)
	if err != nil || !changed {
		t.Fatalf("内容变化时 changed=%v err=%v，期望 true,nil", changed, err)
	}
	changed, err = WriteFileIfChanged(path, []byte("v2"), 0o640)
	if err != nil || !changed {
		t.Fatalf("权限变化时 changed=%v err=%v，期望 true,nil", changed, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("mode = %04o，期望 0640", got)
	}
}
