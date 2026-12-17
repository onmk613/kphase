package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSHA256FileAndBytes(t *testing.T) {
	const want = "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := SHA256Bytes([]byte("hello")); got != want {
		t.Fatalf("SHA256Bytes = %s，期望 %s", got, want)
	}
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := SHA256File(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("SHA256File = %s，期望 %s", got, want)
	}
	if _, err := SHA256File(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("缺失文件应报错")
	}
}
