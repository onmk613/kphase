package encryption

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateConfigIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	key, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	valid, err := render(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(path); err != nil {
		t.Fatalf("合法配置应通过只读校验: %v", err)
	}
	if _, err := os.Stat(path + ".invalid"); !os.IsNotExist(err) {
		t.Fatalf("只读校验不应写 .invalid 副本: %v", err)
	}

	// 权限错误：只读校验必须拒绝，且不能改动原文件或写诊断副本。
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("权限 0644 必须被拒绝并说明 0600，实际 %v", err)
	}
	if _, err := os.Stat(path + ".invalid"); !os.IsNotExist(err) {
		t.Fatalf("权限错误不应写 .invalid 副本: %v", err)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o644 {
		t.Fatalf("只读校验不应修改权限，实际 %04o", info.Mode().Perm())
	}

	// 内容损坏：只读校验必须拒绝，同样不得写 .invalid 或改内容。
	corrupt := []byte("apiVersion: apiserver.config.k8s.io/v1\nkind: EncryptionConfiguration\n")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(path); err == nil {
		t.Fatal("缺 secretbox key 的配置必须被拒绝")
	}
	if _, err := os.Stat(path + ".invalid"); !os.IsNotExist(err) {
		t.Fatalf("只读校验不应写 .invalid 副本: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(corrupt) {
		t.Fatal("只读校验不应修改配置内容")
	}
}
