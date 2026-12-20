package bootstrap

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	tokenapi "k8s.io/cluster-bootstrap/token/api"
	tokenutil "k8s.io/cluster-bootstrap/token/util"
	"k8s.io/cluster-bootstrap/util/tokens"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// Token 是解析后的 bootstrap token，形式为 "<id>.<secret>"。
type Token struct {
	ID     string
	Secret string
}

// String 返回传输形式 "<id>.<secret>"。
func (t Token) String() string { return tokenutil.TokenFromIDAndSecret(t.ID, t.Secret) }

// NewToken 生成一个新的、密码学随机的 bootstrap token。
func NewToken() (Token, error) {
	raw, err := tokenutil.GenerateBootstrapToken()
	if err != nil {
		return Token{}, fmt.Errorf("generate bootstrap token: %w", err)
	}
	id, secret, err := tokens.ParseToken(raw)
	if err != nil {
		return Token{}, fmt.Errorf("parse generated bootstrap token: %w", err)
	}
	return Token{ID: id, Secret: secret}, nil
}

// ParseToken 解析并校验 bootstrap token 字符串。
func ParseToken(raw string) (Token, error) {
	if !tokenutil.IsValidBootstrapToken(raw) {
		return Token{}, fmt.Errorf("invalid bootstrap token: must match [a-z0-9]{6}.[a-z0-9]{16}")
	}
	id, secret, err := tokens.ParseToken(raw)
	if err != nil {
		return Token{}, err
	}
	return Token{ID: id, Secret: secret}, nil
}

// SecretName 返回令牌 ID 对应的 kube-system Secret 名字。
func SecretName(id string) string { return tokenutil.BootstrapTokenSecretName(id) }

// SecretConfig 描述要创建的 bootstrap token Secret。
type SecretConfig struct {
	Token       Token
	Role        clusterconfig.Role
	Description string
	// TTL 是令牌有效期；0 时用默认值，负数或超过 MaxBootstrapTokenTTL 会被拒绝。
	TTL time.Duration
	// Signing 允许该令牌为 cluster-info 签名。
	Signing bool
}

// ValidateTTL 归一化并校验 bootstrap token 的有效期：0 回落默认值，负数或超过
// MaxBootstrapTokenTTL 拒绝。它是 TTL 规则的唯一实现——NewSecret、join token
// 签发与 `kphase token create` 都委托到这里，避免三处各写一份而漂移。
func ValidateTTL(ttl time.Duration) (time.Duration, error) {
	if ttl == 0 {
		return constants.DefaultBootstrapTokenTTL, nil
	}
	if ttl < 0 || ttl > constants.MaxBootstrapTokenTTL {
		return 0, fmt.Errorf("bootstrap token TTL %s is out of range: must be greater than 0 and at most %s",
			ttl, constants.MaxBootstrapTokenTTL)
	}
	return ttl, nil
}

// NewSecret 构建 bootstrap token 对应的 kube-system Secret。
func NewSecret(cfg SecretConfig) (*corev1.Secret, error) {
	var group string
	switch cfg.Role {
	case clusterconfig.RoleWorker:
		group = constants.GroupBootstrappersWorker
	case clusterconfig.RoleMaster:
		group = constants.GroupBootstrappersMaster
	default:
		return nil, fmt.Errorf("unknown role %q", cfg.Role)
	}
	ttl, err := ValidateTTL(cfg.TTL)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{
		tokenapi.BootstrapTokenIDKey:               []byte(cfg.Token.ID),
		tokenapi.BootstrapTokenSecretKey:           []byte(cfg.Token.Secret),
		tokenapi.BootstrapTokenUsageAuthentication: []byte("true"),
		tokenapi.BootstrapTokenExtraGroupsKey:      []byte(group),
	}
	if cfg.Signing {
		data[tokenapi.BootstrapTokenUsageSigningKey] = []byte("true")
	}
	if cfg.Description != "" {
		data[tokenapi.BootstrapTokenDescriptionKey] = []byte(cfg.Description)
	}
	data[tokenapi.BootstrapTokenExpirationKey] = []byte(time.Now().UTC().Add(ttl).Format(time.RFC3339))
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretName(cfg.Token.ID),
			Namespace: constants.KubeSystemNamespace,
		},
		Type: tokenapi.SecretTypeBootstrapToken,
		Data: data,
	}, nil
}
