package certs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/join/certs"
)

func testPaths(t *testing.T) constants.Paths {
	t.Helper()
	return constants.Paths{Root: t.TempDir()}
}

func writeRequired(t *testing.T, paths constants.Paths) {
	t.Helper()
	files := map[string]string{
		certs.FileCACert:            "ca",
		"pki/ca.key":                "ca-key",
		"pki/front-proxy-ca.crt":    "fp-ca",
		"pki/front-proxy-ca.key":    "fp-key",
		"pki/etcd/ca.crt":           "etcd-ca",
		"pki/etcd/ca.key":           "etcd-ca-key",
		certs.FileServiceAccountPub: "sa-pub",
		certs.FileServiceAccountKey: "sa-key",
		certs.FileEncryptionConfig:  "encryption-config",
	}
	for key, content := range files {
		target, err := certs.TargetPath(paths, key)
		if err != nil {
			t.Fatalf("TargetPath(%s): %v", key, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stackedCluster() *clusterconfig.Cluster {
	c := &clusterconfig.Cluster{}
	return c
}

func TestBuildAndWriteRoundTrip(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "cluster-1")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if err := bundle.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	dst := testPaths(t)
	if err := bundle.WriteTo(dst, false, nil); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	for _, key := range []string{certs.FileCACert, "pki/ca.key", "pki/etcd/ca.key"} {
		target, _ := certs.TargetPath(dst, key)
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("read %s: %v", target, err)
		}
		want, _ := bundle.Files[key]
		if string(got) != string(want) {
			t.Errorf("%s 内容不一致", key)
		}
	}
	// 私钥必须是 0600。
	keyPath, _ := certs.TargetPath(dst, "pki/ca.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("ca.key 权限 = %04o, want 0600", info.Mode().Perm())
	}
}

func TestBuildMissingRequiredFileFails(t *testing.T) {
	paths := testPaths(t)
	cluster := stackedCluster()
	if _, err := certs.Build(paths, cluster, "c"); err == nil {
		t.Fatal("缺少 CA 时 Build 必须失败")
	}
}

func TestCAKeyConflictRequiresForce(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	caKey, _ := certs.TargetPath(dst, "pki/ca.key")
	if err := os.MkdirAll(filepath.Dir(caKey), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caKey, []byte("another-ca"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, false, nil); !errors.Is(err, certs.ErrCAKeyConflict) {
		t.Fatalf("err = %v, want ErrCAKeyConflict", err)
	}
	if err := bundle.WriteTo(dst, true, nil); err != nil {
		t.Fatalf("--force 应允许覆盖: %v", err)
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, encoded, err := certs.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := certs.DecodeKey(encoded)
	if err != nil || string(decoded) != string(key) {
		t.Fatalf("DecodeKey round trip: %v", err)
	}
	ciphertext, err := certs.Encrypt(bundle, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := certs.Decrypt(ciphertext, key)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got.ClusterID != "c" || len(got.Files) != len(bundle.Files) {
		t.Fatalf("解密结果不一致: %+v", got)
	}
}

func TestDecryptWrongKeyOrTamperFails(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := certs.GenerateKey()
	other, _, _ := certs.GenerateKey()
	ciphertext, err := certs.Encrypt(bundle, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := certs.Decrypt(ciphertext, other); err == nil {
		t.Fatal("错误的 key 必须解密失败")
	}
	tampered := append([]byte(nil), ciphertext...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := certs.Decrypt(tampered, key); err == nil {
		t.Fatal("被篡改的密文必须解密失败")
	}
}

func TestUnknownFileRejected(t *testing.T) {
	b := certs.New("c")
	b.Files["pki/evil"] = []byte("x")
	if err := b.Validate(); !errors.Is(err, certs.ErrUnknownFile) {
		t.Fatalf("err = %v, want ErrUnknownFile", err)
	}
}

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

// TestWriteToPreflightsEncryptionConflict：证书包按 key 排序写盘，encryption/
// ca.crt/sa.key 都排在 ca.key 之前；冲突必须在写任何文件之前发现。
func TestWriteToPreflightsEncryptionConflict(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst)
	enc, _ := certs.TargetPath(dst, certs.FileEncryptionConfig)
	if err := os.WriteFile(enc, []byte("another-encryption-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 记录 ca.crt 的原始内容：冲突时不能被改写。
	caCertPath, _ := certs.TargetPath(dst, certs.FileCACert)
	before, err := os.ReadFile(caCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, false, nil); !errors.Is(err, certs.ErrCAKeyConflict) {
		t.Fatalf("err = %v, want ErrCAKeyConflict", err)
	}
	after, err := os.ReadFile(caCertPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("冲突时不能改写 ca.crt（预检必须先于所有写操作）")
	}
	gotEnc, _ := os.ReadFile(enc)
	if string(gotEnc) != "another-encryption-key" {
		t.Fatal("冲突时不能改写 encryption/config.yaml")
	}
}

// TestWriteToForceReplacesCAKeyInvalidatesItsLeaves 固定 P0：--replace-pki 真的换掉
// 一个 CA 私钥时，必须删除该 CA 签发的本机叶子证书/私钥及其 kubeconfig，否则
// certs/kubeconfig phase 会把旧叶子误判为"有效且一致"而永不重签。
// 其他 CA 的叶子、SA 密钥与证书包自带的文件不受影响。
func TestWriteToForceReplacesCAKeyInvalidatesItsLeaves(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst) // 与证书包内容相同：不算替换
	// 旧 CA 签发的叶子与 kubeconfig（kubernetes-ca：apiserver + admin）。
	stale := []string{"pki/apiserver.crt", "pki/apiserver.key", "pki/admin.crt", "pki/admin.key"}
	writeStale := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range stale {
		path, err := certs.TargetPath(dst, key)
		if err != nil {
			t.Fatal(err)
		}
		writeStale(path)
	}
	adminConf := dst.KubeconfigPath("admin.conf")
	writeStale(adminConf)
	// front-proxy-ca 的叶子：另一个 CA，不能被误删。
	otherLeaf, _ := certs.TargetPath(dst, "pki/front-proxy-client.crt")
	if err := os.MkdirAll(filepath.Dir(otherLeaf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherLeaf, []byte("front-proxy-client"), 0o600); err != nil {
		t.Fatal(err)
	}
	caKey, _ := certs.TargetPath(dst, "pki/ca.key")
	if err := os.WriteFile(caKey, []byte("old-ca-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	var lines []string
	if err := bundle.WriteTo(dst, true, func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		lines = append(lines, line)
	}); err != nil {
		t.Fatalf("WriteTo(--replace-pki): %v", err)
	}
	for _, key := range stale {
		path, _ := certs.TargetPath(dst, key)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s 由旧 CA 签发，必须被删除（err=%v）", key, err)
		}
	}
	if _, err := os.Stat(adminConf); !os.IsNotExist(err) {
		t.Errorf("引用已删除证书的 admin.conf 必须被删除，否则 kubeconfig phase 会误报完成（err=%v）", err)
	}
	if data, err := os.ReadFile(otherLeaf); err != nil || string(data) != "front-proxy-client" {
		t.Errorf("其他 CA 签发的叶子不应被删除: %q %v", data, err)
	}
	got, _ := os.ReadFile(caKey)
	if string(got) != "ca-key" {
		t.Errorf("ca.key 应已替换为证书包内容，实际 %q", got)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "已使旧 CA 签发的叶子证书失效") {
		t.Errorf("必须报告叶子证书已失效，实际输出：\n%s", joined)
	}
}

// TestWriteToSameCAKeyKeepsLeaves 固定：--replace-pki 但 CA 私钥内容没变时，
// 不得删除任何叶子证书。
func TestWriteToSameCAKeyKeepsLeaves(t *testing.T) {
	src := testPaths(t)
	writeRequired(t, src)
	bundle, err := certs.Build(src, stackedCluster(), "c")
	if err != nil {
		t.Fatal(err)
	}
	dst := testPaths(t)
	writeRequired(t, dst)
	leaf, _ := certs.TargetPath(dst, "pki/apiserver.crt")
	if err := os.WriteFile(leaf, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bundle.WriteTo(dst, true, nil); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if data, err := os.ReadFile(leaf); err != nil || string(data) != "keep" {
		t.Fatalf("CA 私钥未变化时叶子证书必须保留: %q %v", data, err)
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
