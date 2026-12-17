package encryption

import (
	"encoding/base64"
	"strings"

	"sigs.k8s.io/yaml"
)

func encryptionConfigWithSecretbox(key []byte, resources string, secretboxFirst bool) []byte {
	secretKey := secretboxKey{Name: "k", Secret: base64.StdEncoding.EncodeToString(key)}
	secretboxProvider := provider{Secretbox: &secretbox{Keys: []secretboxKey{secretKey}}}
	identityProvider := provider{Identity: &struct{}{}}
	providers := []provider{secretboxProvider, identityProvider}
	if !secretboxFirst {
		providers = []provider{identityProvider, secretboxProvider}
	}
	parts := strings.Split(resources, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	out, _ := yaml.Marshal(encryptionConfig{
		APIVersion: "apiserver.config.k8s.io/v1",
		Kind:       "EncryptionConfiguration",
		Resources:  []resourceGroup{{Resources: parts, Providers: providers}},
	})
	return out
}
