package token

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	tokenapi "k8s.io/cluster-bootstrap/token/api"
	kbsecrets "k8s.io/cluster-bootstrap/util/secrets"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
)

// 按 token 区分的 cluster-info 键前缀。
var tokenClusterInfoPrefixes = []string{
	discovery.ClusterIDJWSPrefix,
	tokenapi.JWSSignatureKeyPrefix,
}

// PruneResult 记录一次过期 token 清理的结果。
type PruneResult struct {
	// TokenIDs 是 cluster-info 中被清理的 token id（按字母序）。
	TokenIDs []string `json:"tokenIDs,omitempty"`
	// Keys 是从 cluster-info 删除的键数量。
	Keys int `json:"keys,omitempty"`
}

// clusterInfoTokenIDs 从 cluster-info 的数据里收集所有按 token 区分的 id。
func clusterInfoTokenIDs(data map[string]string) []string {
	seen := map[string]bool{}
	for key := range data {
		for _, prefix := range tokenClusterInfoPrefixes {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			id := strings.TrimPrefix(key, prefix)
			if tokenIDPattern.MatchString(id) {
				seen[id] = true
			}
			break
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// PruneExpired 删除 cluster-info 中已过期或对应 bootstrap token Secret
// 已不存在的键。只处理 kube-public/cluster-info；过期 token Secret 由
// kube-controller-manager 的 token-cleaner 清理（或 kphase token revoke）。
// dry-run 时只计算、不更新 ConfigMap。
func PruneExpired(ctx context.Context, client kubernetes.Interface, now time.Time, dryRun bool) (*PruneResult, error) {
	if client == nil {
		return nil, fmt.Errorf("join-token: missing Kubernetes client (requires admin kubeconfig on a master)")
	}
	var lastErr error
	for attempt := 0; attempt < clusterInfoAttempts; attempt++ {
		cm, err := getClusterInfo(ctx, client)
		if err != nil {
			return nil, err
		}
		ids := clusterInfoTokenIDs(cm.Data)
		if len(ids) == 0 {
			return &PruneResult{}, nil
		}
		remove, err := expiredTokenIDs(ctx, client, ids, now)
		if err != nil {
			return nil, err
		}
		if len(remove) == 0 {
			return &PruneResult{}, nil
		}
		result := &PruneResult{TokenIDs: remove}
		result.Keys = stripTokenKeys(cm, remove, dryRun)
		if dryRun {
			return result, nil
		}
		switch err := updateClusterInfo(ctx, client, cm); {
		case err == nil:
			return result, nil
		case !apierrors.IsConflict(err):
			return nil, fmt.Errorf("failed to update %s: %w", constants.ClusterInfoName, err)
		default:
			lastErr = err
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return nil, fmt.Errorf("failed to update %s (repeated conflicts with kube-controller-manager): %w",
		constants.ClusterInfoName, lastErr)
}

// getClusterInfo 读取 kube-public/cluster-info，缺失时给出“尚未初始化”的提示。
func getClusterInfo(ctx context.Context, client kubernetes.Interface) (*corev1.ConfigMap, error) {
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%s/%s is missing: the cluster has not been initialized",
			constants.KubePublicNamespace, constants.ClusterInfoName)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s/%s: %w",
			constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	return cm, nil
}

// expiredTokenIDs 返回 cluster-info 中键已过期或 token Secret 已不存在的 ID。
func expiredTokenIDs(ctx context.Context, client kubernetes.Interface, ids []string, now time.Time) ([]string, error) {
	var remove []string
	for _, id := range ids {
		secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
			Get(ctx, bootstrap.SecretName(id), metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			remove = append(remove, id)
		case err != nil:
			return nil, fmt.Errorf("failed to read bootstrap token %s/%s: %w",
				constants.KubeSystemNamespace, bootstrap.SecretName(id), err)
		case kbsecrets.HasExpired(secret, now):
			remove = append(remove, id)
		}
	}
	return remove, nil
}

// stripTokenKeys 删除指定 token 在 cluster-info 里的全部签名键，返回删除的键数。
func stripTokenKeys(cm *corev1.ConfigMap, ids []string, dryRun bool) int {
	keys := 0
	for _, id := range ids {
		for _, prefix := range tokenClusterInfoPrefixes {
			if _, ok := cm.Data[prefix+id]; ok {
				keys++
				if !dryRun {
					delete(cm.Data, prefix+id)
				}
			}
		}
	}
	return keys
}

func updateClusterInfo(ctx context.Context, client kubernetes.Interface, cm *corev1.ConfigMap) error {
	_, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Update(ctx, cm, metav1.UpdateOptions{})
	return err
}
