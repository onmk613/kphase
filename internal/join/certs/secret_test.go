package certs_test

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/join/certs"
)

func TestUploadOverwritesExistingSecret(t *testing.T) {
	ctx := context.Background()
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := certs.GenerateKey()
	client := fake.NewSimpleClientset()
	if err := certs.Upload(ctx, client, bundle, key); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	// 再上传一次必须走 Update 而不是 AlreadyExists。
	if err := certs.Upload(ctx, client, bundle, key); err != nil {
		t.Fatalf("second Upload: %v", err)
	}
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, certs.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if secret.Data[certs.DataKey] == nil {
		t.Fatal("Secret 缺少密文")
	}
	data, err := certs.Download(ctx, client)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if _, err := certs.Decrypt(data, key); err != nil {
		t.Fatalf("下载后解密失败: %v", err)
	}
}

func TestDownloadMissingSecret(t *testing.T) {
	_, err := certs.Download(context.Background(), fake.NewSimpleClientset())
	if err == nil {
		t.Fatal("没有 Secret 时必须报错")
	}
}

// TestUploadMergesAnnotations 固定：Upload 只合并注解，不整体替换——
// kubectl 的 last-applied-configuration 之类的注解属于其他写入方。
func TestUploadMergesAnnotations(t *testing.T) {
	ctx := context.Background()
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := certs.GenerateKey()
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      certs.SecretName,
			Namespace: constants.KubeSystemNamespace,
			Annotations: map[string]string{
				"kubectl.kubernetes.io/last-applied-configuration": "{...}",
				certs.AnnotationKeyHash:                            "stale-hash",
			},
		},
		Data: map[string][]byte{certs.DataKey: []byte("old-bundle")},
	})
	if err := certs.Upload(ctx, client, bundle, key); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, certs.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := secret.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; got != "{...}" {
		t.Errorf("其他写入方的注解被覆盖了: %q", got)
	}
	if got := secret.Annotations[certs.AnnotationKeyHash]; got != certs.KeyFingerprint(key) {
		t.Errorf("cert-key-hash 注解应更新为当前 key 的指纹: %q", got)
	}
	upToDate, err := certs.Uploaded(ctx, client, key)
	if err != nil || !upToDate {
		t.Fatalf("Uploaded = (%v, %v)，期望 true", upToDate, err)
	}
}
