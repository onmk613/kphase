package discovery

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/onmk613/kphase/internal/constants"
)

// clientReader 用 client-go 匿名读取公开的 cluster-info。
// 首次读取时还没有可信的 CA：TLS 不校验，cluster-info 的真实性由引导令牌
// 的 JWS 保证。这里绝不能附带 Bearer bootstrap token：在 TLS 尚未认证的
// 首跳上发送它会被 MITM 直接偷走，之后无论是否校验 CA pin 都追不回来。
// cluster-info 本身是公开信息（kubeadm 同样匿名读取），里面只有 CA、server
// 和各 token 的 JWS/加密信封（没有 token secret）。
// 只在包内使用（Options.Reader 允许替换读取实现），因此不导出。
type clientReader struct {
	// Timeout 限定单次请求的时长。
	Timeout time.Duration
	// NewClient 可注入，便于替换实现。
	NewClient func(cfg *rest.Config) (kubernetes.Interface, error)
}

// newClientReader 返回带指定超时的匿名 reader。
func newClientReader(timeout time.Duration) *clientReader {
	return &clientReader{Timeout: timeout}
}

// ClusterInfo 实现 ConfigMapReader。
func (r *clientReader) ClusterInfo(ctx context.Context, server string) (*corev1.ConfigMap, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cfg := &rest.Config{
		Host:    server,
		Timeout: timeout,
	}
	// 此时还不知道该信任谁：首跳只能先信任 JWS，读到 CA 后再切换。
	// 这里不能带任何凭据；cluster-info 的读取权限必须对匿名开放。
	cfg.Insecure = true
	newClient := r.NewClient
	if newClient == nil {
		newClient = func(cfg *rest.Config) (kubernetes.Interface, error) { return kubernetes.NewForConfig(cfg) }
	}
	client, err := newClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", server, err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsUnauthorized(err) || apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("anonymous read of %s/%s was denied (for older clusters, run kphase node repair on a master first to update the cluster-info RBAC; new versions no longer send the bootstrap token before TLS verification): %w",
				constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		return nil, fmt.Errorf("failed to read %s (%s/%s): %w", server, constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	return cm, nil
}
