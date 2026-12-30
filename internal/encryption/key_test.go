package encryption

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestRenderAndLoadKeyRoundTrip(t *testing.T) {
	key, err := generateKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != keySize {
		t.Fatalf("key length = %d", len(key))
	}
	data, err := render(key)
	if err != nil {
		t.Fatal(err)
	}
	// 必须是合法的 EncryptionConfiguration。
	cfg := &encryptionConfig{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		t.Fatalf("渲染结果不是合法 YAML: %v", err)
	}
	if cfg.Kind != "EncryptionConfiguration" || cfg.APIVersion != "apiserver.config.k8s.io/v1" {
		t.Fatalf("apiVersion/kind 不正确: %s/%s", cfg.APIVersion, cfg.Kind)
	}
	if len(cfg.Resources) != 1 || len(cfg.Resources[0].Providers) != 2 {
		t.Fatalf("providers 结构不正确: %+v", cfg.Resources)
	}
	if cfg.Resources[0].Providers[0].Secretbox == nil || cfg.Resources[0].Providers[1].Identity == nil {
		t.Fatal("provider 顺序必须是 secretbox → identity")
	}
	res := strings.Join(cfg.Resources[0].Resources, ",")
	if !strings.Contains(res, "secrets") || !strings.Contains(res, "configmaps") {
		t.Fatalf("加密的资源范围不正确: %s", res)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateConfigFile(path); err != nil {
		t.Fatalf("validateConfigFile: %v", err)
	}
	loaded, err := keyFromConfig(cfg)
	if err != nil {
		t.Fatalf("keyFromConfig: %v", err)
	}
	if string(loaded) != string(key) {
		t.Fatal("读回的密钥与生成的不一致")
	}
}

func TestRenderRejectsWrongKeySize(t *testing.T) {
	if _, err := render([]byte("short")); err == nil {
		t.Fatal("错误的密钥长度必须报错")
	}
}

func TestLoadKeyRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("apiVersion: v1\nkind: EncryptionConfiguration\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateConfigFile(path); err == nil {
		t.Fatal("没有 secretbox 密钥时必须报错")
	}
	if err := validateConfigFile(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("文件不存在必须报错")
	}
}
