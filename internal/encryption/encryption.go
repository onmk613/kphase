package encryption

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/onmk613/kphase/internal/util/fsutil"
)

// keySize 是 apiserver 要求的 secretbox 密钥长度。
const keySize = 32

// providerName 是记录在配置里的密钥名。
const providerName = "kphase-key-1"

// encryptionConfig 对应 apiserver 的 EncryptionConfiguration，仅覆盖 kphase 渲染的子集。
type encryptionConfig struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Resources  []resourceGroup `json:"resources"`
}

// resourceGroup 是一组被加密的资源。
type resourceGroup struct {
	Resources []string   `json:"resources"`
	Providers []provider `json:"providers"`
}

// provider 是一条加密 provider 条目。
type provider struct {
	Secretbox *secretbox `json:"secretbox,omitzero"`
	Identity  *struct{}  `json:"identity,omitzero"`
}

// secretbox 承载 secretbox 密钥。
type secretbox struct {
	Keys []secretboxKey `json:"keys"`
}

// secretboxKey 是一个具名密钥。
type secretboxKey struct {
	Name   string `json:"name"`
	Secret string `json:"secret"`
}

// generateKey 返回一个新的 secretbox 密钥。
func generateKey() ([]byte, error) {
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成静态加密密钥失败: %w", err)
	}
	return key, nil
}

// render 为给定密钥构造 EncryptionConfiguration。
// 先 secretbox 后 identity：读用 secretbox，写用 secretbox，
// identity 只作为"无法解密时明文的兜底"。
func render(key []byte) ([]byte, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("静态加密密钥长度必须是 %d 字节，实际 %d", keySize, len(key))
	}
	cfg := encryptionConfig{
		APIVersion: "apiserver.config.k8s.io/v1",
		Kind:       "EncryptionConfiguration",
		Resources: []resourceGroup{
			{
				Resources: []string{"secrets", "configmaps"},
				Providers: []provider{
					{Secretbox: &secretbox{Keys: []secretboxKey{{
						Name:   providerName,
						Secret: base64.StdEncoding.EncodeToString(key),
					}}}},
					{Identity: &struct{}{}},
				},
			},
		},
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("序列化静态加密配置失败: %w", err)
	}
	return data, nil
}

// loadKey 从已有配置文件中提取 secretbox 密钥。
func loadKey(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &encryptionConfig{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	if cfg.APIVersion != "apiserver.config.k8s.io/v1" || cfg.Kind != "EncryptionConfiguration" {
		return nil, fmt.Errorf("加密配置的 apiVersion/kind 必须是 apiserver.config.k8s.io/v1 / EncryptionConfiguration")
	}
	for _, resource := range []string{"secrets", "configmaps"} {
		var group *resourceGroup
		for i := range cfg.Resources {
			if resourcesCover(cfg.Resources[i].Resources, resource) {
				group = &cfg.Resources[i]
				break
			}
		}
		if group == nil {
			return nil, fmt.Errorf("加密配置没有覆盖资源 %s", resource)
		}
		if len(group.Providers) == 0 || group.Providers[0].Secretbox == nil || len(group.Providers[0].Secretbox.Keys) == 0 {
			return nil, fmt.Errorf("资源 %s 的首个 provider 必须是带密钥的 secretbox（否则写入会落到 identity 明文）", resource)
		}
	}
	return keyFromConfig(cfg)
}

// resourcesCover 报告 EncryptionConfiguration 的 resources 列表是否覆盖某个
// 核心资源。Kubernetes 允许 "*" 通配所有资源。
func resourcesCover(resources []string, want string) bool {
	for _, resource := range resources {
		switch strings.TrimSpace(resource) {
		case want, "*":
			return true
		}
	}
	return false
}

// keyFromConfig 返回解析后配置中的第一个 secretbox 密钥。
func keyFromConfig(cfg *encryptionConfig) ([]byte, error) {
	for _, res := range cfg.Resources {
		for _, p := range res.Providers {
			if p.Secretbox == nil {
				continue
			}
			for _, k := range p.Secretbox.Keys {
				raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k.Secret))
				if err != nil {
					return nil, fmt.Errorf("密钥 %s 不是合法的 base64: %w", k.Name, err)
				}
				if len(raw) != keySize {
					return nil, fmt.Errorf("密钥 %s 长度必须是 %d 字节，实际 %d", k.Name, keySize, len(raw))
				}
				return raw, nil
			}
		}
	}
	return nil, fmt.Errorf("配置里没有 secretbox 密钥")
}

// EnsureConfig 确保 path 上存在静态加密配置。
// 返回值表示是否新写入（false 表示复用已有密钥，未改动任何内容）。
// allowCreate 只在首次 init 时为 true：已安装 master（或加入中的 master）缺失
// 该文件时必须失败，而不是生成新 key——新 key 会让已有 Secret 永久不可读。
// 安全约束：**绝不**因为“现有文件不可解析/缺 secretbox key”就生成新密钥覆盖。
func EnsureConfig(path string, allowCreate bool) (bool, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("静态加密配置 %s 必须是普通文件（当前 mode=%s）", path, info.Mode().Type())
		}
		if info.Mode().Perm()&0o077 != 0 {
			return false, fmt.Errorf("静态加密配置 %s 的权限是 %04o，必须仅 root 可读（0600）", path, info.Mode().Perm())
		}
	}
	if fsutil.FileExists(path) {
		if _, err := loadKey(path); err == nil {
			return false, nil
		} else {
			// 保留一份诊断副本，但绝不覆盖原文件。
			backup := path + ".invalid"
			if !fsutil.FileExists(backup) {
				if data, readErr := os.ReadFile(path); readErr == nil {
					if writeErr := fsutil.WriteFileAtomic(backup, data, 0o600); writeErr != nil {
						return false, fmt.Errorf("备份不可用的加密配置失败: %w", writeErr)
					}
				}
			}
			return false, fmt.Errorf(
				"现有静态加密配置 %s 不可用（%v）；为避免轮换密钥导致已有 Secret 永久无法解密，"+
					"kphase 不会自动重建。请恢复该文件；确认集群没有任何加密数据时，可先移走 %s 再重试",
				path, err, path)
		}
	}
	if !allowCreate {
		return false, fmt.Errorf("静态加密配置 %s 不存在；已安装/加入中的 master 不会自动生成新密钥"+
			"（会让已有 Secret 永久无法解密）。请从备份或证书包恢复该文件；确认集群没有任何加密数据后，"+
			"在首次 init 时重新生成", path)
	}
	key, err := generateKey()
	if err != nil {
		return false, err
	}
	content, err := render(key)
	if err != nil {
		return false, err
	}
	if err := fsutil.WriteFileAtomic(path, content, 0o600); err != nil {
		return false, fmt.Errorf("写入 %s 失败: %w", path, err)
	}
	return true, nil
}
