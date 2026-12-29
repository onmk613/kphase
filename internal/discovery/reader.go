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

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/constants"
)

// clientReader 用 client-go 读取公开的 cluster-info：首跳匿名且不校验证书，
// 验明 CA 后的复读改用 CA 验证的 TLS，并以 bootstrap token 认证。
// 首次读取时还没有可信的 CA：TLS 不校验，cluster-info 的真实性由引导令牌
// 的 JWS 保证。首跳绝不能附带 Bearer bootstrap token：在 TLS 尚未认证时
// 发送它会被 MITM 直接偷走，之后无论是否校验 CA pin 都追不回来。
// cluster-info 本身是公开信息（kubeadm 同样匿名读取），里面只有 CA、server
// 和各 token 的 JWS/加密信封（没有 token secret）。
// 只在包内使用（Options.Reader 允许替换读取实现），因此不导出。
type clientReader struct {
	// Timeout 限定单次请求的时长。
	Timeout time.Duration
	// NewClient 可注入，便于替换实现。
	NewClient func(cfg *rest.Config) (kubernetes.Interface, error)
}

// newClientReader 返回带指定超时的 reader（首跳匿名、复读用 CA 验证并认证）。
func newClientReader(timeout time.Duration) *clientReader {
	return &clientReader{Timeout: timeout}
}

// ClusterInfo 实现 ConfigMapReader。
func (r *clientReader) ClusterInfo(ctx context.Context, server string) (*corev1.ConfigMap, error) {
	cfg := &rest.Config{
		Host:    server,
		Timeout: r.timeout(),
	}
	// 此时还不知道该信任谁：首跳只能先信任 JWS，读到 CA 后再切换。
	// 这里不能带任何凭据；cluster-info 的读取权限必须对匿名开放。
	cfg.Insecure = true
	cm, err := r.read(ctx, cfg)
	if err != nil {
		if apierrors.IsUnauthorized(err) || apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("anonymous read of %s/%s was denied (for older clusters, run kphase node repair on a master first to update the cluster-info RBAC; new versions no longer send the bootstrap token before TLS verification): %w",
				constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		return nil, fmt.Errorf("failed to read %s (%s/%s): %w", server, constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	return cm, nil
}

// ClusterInfoAuthenticated 实现 AuthenticatedConfigMapReader。
// 调用方必须先把首跳 JWS 验明的 CA 传进来：这里用该 CA 验证服务端 TLS，
// 通过后才把 bootstrap token 作为 Bearer 凭据发出去。绝不能设置 Insecure，
// 否则 token 会在 TLS 尚未认证时泄露给中间人。
func (r *clientReader) ClusterInfoAuthenticated(ctx context.Context, server string, caPEM []byte, token bootstrap.Token) (*corev1.ConfigMap, error) {
	if len(caPEM) == 0 {
		return nil, fmt.Errorf("cluster-info: refusing to send the bootstrap token without a CA to verify the server")
	}
	if token.ID == "" || token.Secret == "" {
		return nil, fmt.Errorf("cluster-info: a bootstrap token is required for the authenticated read")
	}
	cfg := &rest.Config{
		Host:        server,
		BearerToken: token.String(),
		Timeout:     r.timeout(),
		TLSClientConfig: rest.TLSClientConfig{
			CAData: caPEM,
		},
	}
	cm, err := r.read(ctx, cfg)
	if err != nil {
		if apierrors.IsUnauthorized(err) || apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("authenticated read of %s/%s was denied (run kphase node repair on a master to update the cluster-info RBAC for system:authenticated): %w",
				constants.KubePublicNamespace, constants.ClusterInfoName, err)
		}
		return nil, fmt.Errorf("failed to read %s over the CA-verified channel (%s/%s): %w", server, constants.KubePublicNamespace, constants.ClusterInfoName, err)
	}
	return cm, nil
}

func (r *clientReader) timeout() time.Duration {
	if r.Timeout <= 0 {
		return 5 * time.Second
	}
	return r.Timeout
}

// read 用给定 rest.Config 读取 cluster-info；凭据与 CA 校验方式完全由 cfg 决定。
func (r *clientReader) read(ctx context.Context, cfg *rest.Config) (*corev1.ConfigMap, error) {
	newClient := r.NewClient
	if newClient == nil {
		newClient = func(cfg *rest.Config) (kubernetes.Interface, error) { return kubernetes.NewForConfig(cfg) }
	}
	client, err := newClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build a client for %s: %w", cfg.Host, err)
	}
	return client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
}
