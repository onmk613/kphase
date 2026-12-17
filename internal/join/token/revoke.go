package token

import (
	"context"
	"fmt"
	"regexp"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
)

// tokenIDPattern 是 bootstrap token 的 id 部分：6 个小写字母/数字。
var tokenIDPattern = regexp.MustCompile(`^[a-z0-9]{6}$`)

// ErrTokenNotFound 表示要撤销的 token 在集群里不存在。
// 调用方据此给出清晰的"不存在"提示，而不是把 apiserver 的 NotFound 原样抛出。
var ErrTokenNotFound = fmt.Errorf("join-token: 引导令牌不存在")

// Revoke 撤销一个 bootstrap token：删除 kube-system/bootstrap-token-<id> Secret，
// 并清理 kube-public/cluster-info 里为它写入的全部按 token JWS 键。留着 JWS 不会让令牌重新生效（鉴权只看 Secret），但会让 cluster-info
// 里堆满死令牌的签名，也会误导排障。
//
// idOrToken 可以是 6 位的 token id，也可以是完整的 "<id>.<secret>"。
// token 不存在时返回包装了 ErrTokenNotFound 的错误；清理 cluster-info 的写入
// 与 kube-controller-manager 并发时会以冲突重试。
func Revoke(ctx context.Context, client kubernetes.Interface, idOrToken string) error {
	if client == nil {
		return fmt.Errorf("join-token: 缺少 Kubernetes 客户端（需要 master 上的 admin kubeconfig）")
	}
	id, err := tokenID(idOrToken)
	if err != nil {
		return err
	}
	secretName := bootstrap.SecretName(id)
	err = client.CoreV1().Secrets(constants.KubeSystemNamespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	switch {
	case apierrors.IsNotFound(err):
		// Secret 不在：仍然顺手清掉可能残留的 JWS，但要把"不存在"明确告诉操作者。
		if cleanupErr := removeSignatures(ctx, client, id); cleanupErr != nil {
			return fmt.Errorf("%w：集群里没有 %s/%s（清理 cluster-info 残留签名也失败: %v）", ErrTokenNotFound, constants.KubeSystemNamespace, secretName, cleanupErr)
		}
		return fmt.Errorf("%w：集群里没有 %s/%s", ErrTokenNotFound, constants.KubeSystemNamespace, secretName)
	case err != nil:
		return fmt.Errorf("删除引导令牌 %s 失败: %w", secretName, err)
	}
	if err := removeSignatures(ctx, client, id); err != nil {
		// 令牌已经失效，JWS 只是残留：不把撤销整体判为失败，但要把残留说出来。
		return fmt.Errorf("引导令牌 %s 已删除，但清理 cluster-info 里的签名失败（不影响撤销，KCM 稍后也会清理）: %w", secretName, err)
	}
	return nil
}

// tokenID 从 6 位 id 或完整令牌中取出 id。
func tokenID(idOrToken string) (string, error) {
	if token, err := bootstrap.ParseToken(idOrToken); err == nil {
		return token.ID, nil
	}
	if tokenIDPattern.MatchString(idOrToken) {
		return idOrToken, nil
	}
	return "", fmt.Errorf("无效的 token id %q：应为 6 位小写字母/数字（如 abcdef），或完整的 <id>.<secret>", idOrToken)
}

// removeSignatures 从 kube-public/cluster-info 删除该令牌的 JWS；
// 键不存在时不做任何写入。与 KCM 的 bootstrap-signer 并发更新时重读重试。
func removeSignatures(ctx context.Context, client kubernetes.Interface, id string) error {
	kubeconfigKey := tokenapi.JWSSignatureKeyPrefix + id
	clusterIDKey := discovery.ClusterIDJWSPrefix + id
	var lastErr error
	for i := 0; i < clusterInfoAttempts; i++ {
		cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取 %s/%s 失败: %w", constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		_, hasKubeconfig := cm.Data[kubeconfigKey]
		_, hasClusterID := cm.Data[clusterIDKey]
		if !hasKubeconfig && !hasClusterID {
			return nil
		}
		delete(cm.Data, kubeconfigKey)
		delete(cm.Data, clusterIDKey)
		if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(ctx, cm, metav1.UpdateOptions{}); err == nil {
			return nil
		} else if !apierrors.IsConflict(err) {
			return fmt.Errorf("更新 %s 失败: %w", constants.ClusterInfoName, err)
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	return fmt.Errorf("更新 %s 失败（与 kube-controller-manager 反复冲突）: %w", constants.ClusterInfoName, lastErr)
}
