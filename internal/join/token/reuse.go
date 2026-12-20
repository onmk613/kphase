package token

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
)

// minReuseRemaining 是复用已有 token 要求的最短剩余有效期。
// 剩余时间太短时，刚打印的 join 命令可能很快失效；这种 token 不复用，改发新 token
// （旧 token 在到期前仍然有效）。
const minReuseRemaining = 5 * time.Minute

// reusableToken 是可以在本次签发中复用的已有 token。
type reusableToken struct {
	token  bootstrap.Token
	secret *corev1.Secret
}

// findReusableToken 在 cluster-info 里寻找同角色且尚未过期的 token。
// 多个都匹配时取到期时间最晚的一个（相同则取 id 最小的），保证选择稳定。
// 复用会刷新该 token 的签名，但不会新增 cluster-info 键。
func findReusableToken(
	ctx context.Context,
	client kubernetes.Interface,
	infoData map[string]string,
	role clusterconfig.Role,
	ttl time.Duration,
	now time.Time,
) (*reusableToken, error) {
	var best *reusableToken
	var bestExpiry time.Time
	for _, id := range clusterInfoTokenIDs(infoData) {
		secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
			Get(ctx, bootstrap.SecretName(id), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read bootstrap token %s/%s: %w",
				constants.KubeSystemNamespace, bootstrap.SecretName(id), err)
		}
		if !tokenHasRole(secret, role) {
			continue
		}
		token, ok := tokenFromSecret(secret)
		if !ok || token.ID != id {
			continue
		}
		expiry, err := tokenExpiry(secret)
		// 复用的前提是 token 的剩余有效期不超过本次请求的 TTL；
		// 否则 `--ttl 1m` 会“复用”一条还有两小时的旧 token，缩短有效期的承诺失效。
		if err != nil || expiry.Sub(now) < minReuseRemaining || expiry.After(now.Add(ttl)) {
			continue
		}
		if best == nil || expiry.After(bestExpiry) ||
			(expiry.Equal(bestExpiry) && id < best.token.ID) {
			best = &reusableToken{token: token, secret: secret}
			bestExpiry = expiry
		}
	}
	return best, nil
}

// tokenHasRole 报告 token Secret 的额外组里是否包含指定 kphase 角色组。
func tokenHasRole(secret *corev1.Secret, role clusterconfig.Role) bool {
	want := constants.GroupBootstrappersWorker
	if role == clusterconfig.RoleMaster {
		want = constants.GroupBootstrappersMaster
	}
	for _, group := range strings.Split(string(secret.Data[tokenapi.BootstrapTokenExtraGroupsKey]), ",") {
		if strings.TrimSpace(group) == want {
			return true
		}
	}
	return false
}

// tokenFromSecret 从 bootstrap token Secret 取出 id 与 secret。
func tokenFromSecret(secret *corev1.Secret) (bootstrap.Token, bool) {
	id := strings.TrimSpace(string(secret.Data[tokenapi.BootstrapTokenIDKey]))
	secretValue := strings.TrimSpace(string(secret.Data[tokenapi.BootstrapTokenSecretKey]))
	if id == "" || secretValue == "" {
		return bootstrap.Token{}, false
	}
	return bootstrap.Token{ID: id, Secret: secretValue}, true
}

// tokenExpiry 读取 bootstrap token Secret 的过期时间。
func tokenExpiry(secret *corev1.Secret) (time.Time, error) {
	raw := strings.TrimSpace(string(secret.Data[tokenapi.BootstrapTokenExpirationKey]))
	if raw == "" {
		return time.Time{}, fmt.Errorf("bootstrap token %s has no expiration", secret.Name)
	}
	expiry, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to parse expiration of bootstrap token %s: %w", secret.Name, err)
	}
	return expiry, nil
}
