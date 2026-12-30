package encryption

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnsureConfigRefusesCorruptFile: 现有配置不可用时必须失败，而不是生成新密钥
// 覆盖——否则已有 Secret 会永久无法解密。原文件与诊断副本都必须保留。
func TestEnsureConfigRefusesCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	corrupt := []byte("this: is: not: valid")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	created, err := EnsureConfig(path, true)
	if err == nil {
		t.Fatal("损坏的配置必须报错，不能静默轮换密钥")
	}
	if created {
		t.Fatal("报错路径不能报告 created=true")
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(corrupt) {
		t.Fatal("原配置必须保持不变（不能被新密钥覆盖）")
	}
	// 原文件必须留有诊断副本。
	if _, err := os.Stat(path + ".invalid"); err != nil {
		t.Fatalf("损坏文件应被备份: %v", err)
	}
	if err := validateConfigFile(path); err == nil {
		t.Fatal("原配置仍应不可用（未被覆盖）")
	}
}

// 一个“语法合法但没有 secretbox key”的配置同样不能被自动轮换。
func TestEnsureConfigRefusesConfigWithoutSecretboxKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := []byte("apiVersion: apiserver.config.k8s.io/v1\nkind: EncryptionConfiguration\nresources:\n- resources: [secrets]\n  providers:\n  - identity: {}\n")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureConfig(path, true); err == nil {
		t.Fatal("没有 secretbox 密钥的现有配置必须报错，不能生成新密钥")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(content) {
		t.Fatal("现有配置未被修改")
	}
}

// TestEnsureConfigRejectsPlaintextOrIncompleteSemantics 固定 P2-12：文件里
// 有 secretbox key 不等于静态加密真的生效。identity 在首位或没覆盖
// configmaps 的现有配置必须 fail-closed，不能报告“可复用”。
func TestEnsureConfigRejectsPlaintextOrIncompleteSemantics(t *testing.T) {
	key, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name           string
		resources      string
		secretboxFirst bool
	}{
		{"identity first", "secrets, configmaps", false},
		{"configmaps missing", "secrets", true},
		{"secrets missing", "configmaps", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			content := encryptionConfigWithSecretbox(key, tc.resources, tc.secretboxFirst)
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := EnsureConfig(path, true); err == nil {
				t.Fatal("语义不安全的已有加密配置必须被拒绝，不能当成可复用")
			}
			after, _ := os.ReadFile(path)
			if string(after) != string(content) {
				t.Fatal("拒绝路径不得改写现有加密配置")
			}
		})
	}
}

// TestEnsureConfigRejectsInsecureMode 覆盖已有密钥文件权限漂移。
func TestEnsureConfigRejectsInsecureMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	key, _ := generateKey()
	content := encryptionConfigWithSecretbox(key, "secrets, configmaps", true)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureConfig(path, true); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("组/其他可读的密钥配置必须被拒绝，got %v", err)
	}
}

// TestEnsureConfigRefusesMissingWhenNotInit: 已安装/加入中的 master 缺失配置
// 时必须 fail-closed，绝不能生成新 key。
func TestEnsureConfigRefusesMissingWhenNotInit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "encryption", "config.yaml")
	created, err := EnsureConfig(path, false)
	if err == nil {
		t.Fatal("非 init 场景缺失加密配置必须报错")
	}
	if created {
		t.Fatal("报错路径不能报告 created=true")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("失败时不能写出新配置")
	}
}
