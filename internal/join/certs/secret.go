package certs

import (
	"context"
	"fmt"
	"maps"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/onmk613/kphase/internal/constants"
)

// SecretName 是存放加密证书包的 Secret 名称。
const SecretName = "kphase-certs"

// DataKey 是 Secret 中密文的键。
const DataKey = "certificates"

// Upload 加密证书包并写入 kube-system/kphase-certs。
// 已存在时覆盖 Data：master 凭证签发（kphase token create --role master）会
// 轮换 certificateKey，已有的 master join 命令随即失效。
// Annotations 只合并不整体替换：kubectl.kubernetes.io/last-applied-configuration
// 之类的注解属于其他写入方，整体覆盖会在下一次 kubectl apply 时产生冲突。
func Upload(ctx context.Context, client kubernetes.Interface, bundle *Bundle, key []byte) error {
	if client == nil {
		return fmt.Errorf("join-certs: missing Kubernetes client")
	}
	ciphertext, err := Encrypt(bundle, key)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        SecretName,
			Namespace:   constants.KubeSystemNamespace,
			Annotations: map[string]string{AnnotationKeyHash: KeyFingerprint(key)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{DataKey: ciphertext},
	}
	existing, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, SecretName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("failed to create certificate Secret %s: %w", SecretName, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("failed to read certificate Secret %s: %w", SecretName, err)
	}
	existing.Data = secret.Data
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	maps.Copy(existing.Annotations, secret.Annotations)
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to update certificate Secret %s: %w", SecretName, err)
	}
	return nil
}

// AnnotationKeyHash 是 Secret 上记录 certificateKey 指纹的注解键；Uploaded 用它
// 判断集群里的证书包是否由当前 key 加密，而不暴露 key 本身。
const AnnotationKeyHash = "kphase.io/cert-key-hash"

// Uploaded 报告集群里的证书包是否由该 certificateKey 加密。
// token 签发在 Upload 之后用它做写后校验，避免“返回成功但 Secret 未更新”。
func Uploaded(ctx context.Context, client kubernetes.Interface, key []byte) (bool, error) {
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, SecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if secret.Annotations[AnnotationKeyHash] != KeyFingerprint(key) {
		return false, nil
	}
	return len(secret.Data[DataKey]) > 0, nil
}

// Download 读取 kube-system/kphase-certs 的密文。
func Download(ctx context.Context, client kubernetes.Interface) ([]byte, error) {
	if client == nil {
		return nil, fmt.Errorf("join-certs: missing Kubernetes client")
	}
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, SecretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("the cluster has no %s/%s: master join requires creating a token on a master with kphase token create --role master", constants.KubeSystemNamespace, SecretName)
		}
		if apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("not permitted to read %s/%s: confirm you are using the master role (--control-plane; worker tokens cannot read the certificate bundle)", constants.KubeSystemNamespace, SecretName)
		}
		return nil, fmt.Errorf("failed to read certificate Secret %s: %w", SecretName, err)
	}
	data := secret.Data[DataKey]
	if len(data) == 0 {
		return nil, fmt.Errorf("%s/%s is missing %s", constants.KubeSystemNamespace, SecretName, DataKey)
	}
	return data, nil
}
