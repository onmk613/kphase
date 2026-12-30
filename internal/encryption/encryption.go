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
		return nil, fmt.Errorf("failed to generate encryption-at-rest key: %w", err)
	}
	return key, nil
}

// render 为给定密钥构造 EncryptionConfiguration。
// 先 secretbox 后 identity：读用 secretbox，写用 secretbox，
// identity 只作为"无法解密时明文的兜底"。
func render(key []byte) ([]byte, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("encryption-at-rest key must be %d bytes, got %d", keySize, len(key))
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
		return nil, fmt.Errorf("failed to marshal encryption-at-rest configuration: %w", err)
	}
	return data, nil
}

// validateConfigFile 判断已有配置文件是否可复用：格式正确、覆盖 secrets 与
// configmaps、首 provider 是带密钥的 secretbox，且密钥可解析。
func validateConfigFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cfg := &encryptionConfig{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("failed to parse %s: %w", path, err)
	}
	if cfg.APIVersion != "apiserver.config.k8s.io/v1" || cfg.Kind != "EncryptionConfiguration" {
		return fmt.Errorf("encryption configuration apiVersion/kind must be apiserver.config.k8s.io/v1 / EncryptionConfiguration")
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
			return fmt.Errorf("encryption configuration does not cover resource %s", resource)
		}
		if len(group.Providers) == 0 || group.Providers[0].Secretbox == nil || len(group.Providers[0].Secretbox.Keys) == 0 {
			return fmt.Errorf("the first provider for resource %s must be secretbox with a key (otherwise writes fall back to plaintext identity)", resource)
		}
	}
	_, err = keyFromConfig(cfg)
	return err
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
					return nil, fmt.Errorf("key %s is not valid base64: %w", k.Name, err)
				}
				if len(raw) != keySize {
					return nil, fmt.Errorf("key %s must be %d bytes, got %d", k.Name, keySize, len(raw))
				}
				return raw, nil
			}
		}
	}
	return nil, fmt.Errorf("configuration has no secretbox key")
}

// EnsureConfig 确保 path 上存在静态加密配置。
// 返回值表示是否新写入（false 表示复用已有密钥，未改动任何内容）。
// allowCreate 只在首次 init 时为 true：已安装 master（或加入中的 master）缺失
// 该文件时必须失败，而不是生成新 key——新 key 会让已有 Secret 永久不可读。
// 安全约束：**绝不**因为“现有文件不可解析/缺 secretbox key”就生成新密钥覆盖。
func EnsureConfig(path string, allowCreate bool) (bool, error) {
	if info, err := os.Lstat(path); err == nil {
		if err := validateConfigMode(path, info); err != nil {
			return false, err
		}
	}
	if fsutil.FileExists(path) {
		if err := validateConfigFile(path); err == nil {
			return false, nil
		} else {
			// 保留一份诊断副本，但绝不覆盖原文件。
			backup := path + ".invalid"
			if !fsutil.FileExists(backup) {
				if data, readErr := os.ReadFile(path); readErr == nil {
					if writeErr := fsutil.WriteFileAtomic(backup, data, 0o600); writeErr != nil {
						return false, fmt.Errorf("failed to back up unusable encryption configuration: %w", writeErr)
					}
				}
			}
			return false, fmt.Errorf(
				"existing encryption-at-rest configuration %s is unusable (%v); to avoid rotating the key and making existing Secrets permanently undecryptable, "+
					"kphase will not rebuild it automatically. Restore the file; if you are sure the cluster has no encrypted data, move %s aside and retry",
				path, err, path)
		}
	}
	if !allowCreate {
		return false, fmt.Errorf("encryption-at-rest configuration %s does not exist; an installed or joining master will not generate a new key automatically "+
			"(that would make existing Secrets permanently undecryptable). Restore the file from a backup or certificate bundle; if you are sure the cluster has no encrypted data, "+
			"regenerate it during the initial init", path)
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
		return false, fmt.Errorf("failed to write %s: %w", path, err)
	}
	return true, nil
}

// validateConfigMode 校验已有配置的路径类型与权限。EnsureConfig 与
// ValidateConfig 共用这组判定，保证 Check 与修复对“可用”的理解一致。
func validateConfigMode(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("encryption-at-rest configuration %s must be a regular file (current mode=%s)", path, info.Mode().Type())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("encryption-at-rest configuration %s has permissions %04o; it must be readable only by root (0600)", path, info.Mode().Perm())
	}
	return nil
}

// ValidateConfig 只读校验 path 上的静态加密配置是否仍然可复用：路径必须是
// 普通文件、权限只属于属主（组/其他位必须为 0，正常为 0600）、validateConfigFile 成功。
// 它绝不写 .invalid 诊断副本，也不修改原文件；control-plane Check 用它，
// 失败时让 Run 调用 EnsureConfig 给出 fail-closed 的可操作错误。
func ValidateConfig(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("encryption-at-rest configuration %s is unavailable: %w", path, err)
	}
	if err := validateConfigMode(path, info); err != nil {
		return err
	}
	if err := validateConfigFile(path); err != nil {
		return fmt.Errorf("existing encryption-at-rest configuration %s is unusable: %w", path, err)
	}
	return nil
}
