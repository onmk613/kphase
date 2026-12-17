package encryption

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureConfigIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "encryption", "config.yaml")

	created, err := EnsureConfig(path, true)
	if err != nil {
		t.Fatalf("EnsureConfig: %v", err)
	}
	if !created {
		t.Fatal("首次调用应该创建配置")
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("密钥文件权限必须是 0600，实际 %04o", info.Mode().Perm())
	}
	if !strings.Contains(string(first), "EncryptionConfiguration") {
		t.Fatal("配置缺少 apiVersion/kind")
	}

	// 再次调用必须复用同一把密钥（否则已有 Secret 无法解密）。
	created, err = EnsureConfig(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("已有合法配置时不应重建")
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) {
		t.Fatal("重复调用改变了加密配置（密钥被轮换）")
	}
}
