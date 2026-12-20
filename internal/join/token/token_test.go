package token

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	joincerts "github.com/onmk613/kphase/internal/join/certs"
	"github.com/onmk613/kphase/internal/kubeconfig"
	"github.com/onmk613/kphase/internal/pki"
)

func testCA(t *testing.T) []byte {
	t.Helper()
	ca, err := pki.NewCA("kubernetes-ca", "", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return pki.EncodeCertPEM(ca.Cert)
}

func testPaths(t *testing.T, caPEM []byte) constants.Paths {
	t.Helper()
	paths := constants.Paths{Root: t.TempDir()}
	target := paths.CertPath(constants.CACertName)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	return paths
}

func clusterInfo(t *testing.T, caPEM []byte) *corev1.ConfigMap {
	t.Helper()
	blob, err := kubeconfig.Marshal(kubeconfig.Build(kubeconfig.Config{
		User:       constants.UserKubeletBootstrap,
		Server:     "https://10.0.0.1:6443",
		CACertData: caPEM,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
		Data: map[string]string{
			tokenapi.KubeConfigKey: string(blob),
		},
	}
}

func stateConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterStateName, Namespace: constants.KubeSystemNamespace},
		Data:       map[string]string{"clusterID": "cid-1"},
	}
}

// writeBundleFiles 写全 master 证书包所需的文件；ca.crt 使用集群真实 CA，
// 因为 token 包会校验本机 CA 与 cluster-info 一致。
func writeBundleFiles(t *testing.T, paths constants.Paths, caPEM []byte) {
	t.Helper()
	files := map[string][]byte{
		joincerts.FileCACert:            caPEM,
		"pki/ca.key":                    []byte("ca-key"),
		"pki/front-proxy-ca.crt":        []byte("fp-ca"),
		"pki/front-proxy-ca.key":        []byte("fp-key"),
		"pki/etcd/ca.crt":               []byte("etcd-ca"),
		"pki/etcd/ca.key":               []byte("etcd-ca-key"),
		joincerts.FileServiceAccountPub: []byte("sa-pub"),
		joincerts.FileServiceAccountKey: []byte("sa-key"),
		joincerts.FileEncryptionConfig:  []byte("apiVersion: apiserver.config.k8s.io/v1\nkind: EncryptionConfiguration\n"),
	}
	for key, content := range files {
		target, err := joincerts.TargetPath(paths, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIssueWorkerOnlyCreatesTokenAndSignatures(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace},
			Data:       map[string][]byte{joincerts.DataKey: []byte("old-bundle")},
		})

	// Role 留空：与 `kphase token create` 的默认行为一致，应签发 worker。
	m, err := Issue(ctx, Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   paths,
		Client:  client,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if m.Role != clusterconfig.RoleWorker {
		t.Fatalf("默认角色 = %s, want worker", m.Role)
	}
	if len(m.CertificateKey) != 0 {
		t.Fatal("worker 不应生成 certificateKey")
	}
	if !slices.Equal(mustHashes(t, caPEM), m.CACertHashes) {
		t.Fatalf("CA pin = %v", m.CACertHashes)
	}
	if remaining := time.Until(m.ExpiresAt); remaining < constants.DefaultBootstrapTokenTTL-time.Minute ||
		remaining > constants.DefaultBootstrapTokenTTL+time.Minute {
		t.Fatalf("默认 TTL 剩余 %s，期望约 %s", remaining, constants.DefaultBootstrapTokenTTL)
	}

	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, bootstrap.SecretName(m.Token.ID), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("bootstrap token Secret 未写入: %v", err)
	}
	if got := string(secret.Data[tokenapi.BootstrapTokenExtraGroupsKey]); got != constants.GroupBootstrappersWorker {
		t.Fatalf("worker 令牌分组 = %q", got)
	}
	if got := string(secret.Data[tokenapi.BootstrapTokenUsageSigningKey]); got != "true" {
		t.Fatal("令牌必须带 usage-bootstrap-signing")
	}

	// worker 不得碰证书包。
	bundle, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, joincerts.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(bundle.Data[joincerts.DataKey]) != "old-bundle" {
		t.Fatal("worker token 不应改写 kphase-certs")
	}

	// JWS 必须在 Issue 返回时就可校验，不能等 KCM 异步补签。
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := bootstrap.ParseClusterInfoConfigMap(cm, m.Token)
	if err != nil {
		t.Fatalf("cluster-info JWS 校验失败: %v", err)
	}
	if !bytes.Equal(info.CA, caPEM) {
		t.Fatal("cluster-info 的 CA 不一致")
	}
	if cm.Data[discovery.ClusterIDKey] != "cid-1" {
		t.Fatalf("clusterID = %q", cm.Data[discovery.ClusterIDKey])
	}
	if !bootstrap.VerifyDetachedSignature(cm.Data[discovery.ClusterIDJWSPrefix+m.Token.ID], "cid-1", m.Token) {
		t.Fatal("集群身份 JWS 校验失败")
	}
}

func TestIssueMasterRotatesCertificateBundle(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	writeBundleFiles(t, paths, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace},
			Data:       map[string][]byte{joincerts.DataKey: []byte("old-bundle")},
		})

	m, err := Issue(ctx, Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   paths,
		Client:  client,
		Role:    clusterconfig.RoleMaster,
		TTL:     time.Hour,
	})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if m.Role != clusterconfig.RoleMaster {
		t.Fatalf("角色 = %s", m.Role)
	}
	if len(m.CertificateKey) != joincerts.KeySize {
		t.Fatalf("certificateKey 长度 = %d", len(m.CertificateKey))
	}

	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, joincerts.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("证书包未写入: %v", err)
	}
	if secret.Annotations["kphase.io/cert-key-hash"] != joincerts.KeyFingerprint(m.CertificateKey) {
		t.Fatal("证书包没有绑定本次 certificateKey")
	}
	bundle, err := joincerts.Decrypt(secret.Data[joincerts.DataKey], m.CertificateKey)
	if err != nil {
		t.Fatalf("解密证书包: %v", err)
	}
	if _, ok := bundle.Files["pki/ca.key"]; !ok {
		t.Fatal("证书包缺少 ca.key")
	}

	tokenSecret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, bootstrap.SecretName(m.Token.ID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(tokenSecret.Data[tokenapi.BootstrapTokenExtraGroupsKey]); got != constants.GroupBootstrappersMaster {
		t.Fatalf("master 令牌分组 = %q", got)
	}

	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap.ParseClusterInfoConfigMap(cm, m.Token); err != nil {
		t.Fatalf("cluster-info JWS 校验失败: %v", err)
	}
}

func TestIssueRejectsTTLAboveMaximum(t *testing.T) {
	caPEM := testCA(t)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   testPaths(t, caPEM),
		Client:  client,
		TTL:     constants.MaxBootstrapTokenTTL + time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "TTL") {
		t.Fatalf("应拒绝超过上限的 TTL，got %v", err)
	}
	secrets, listErr := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(context.Background(), metav1.ListOptions{})
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(secrets.Items) != 0 {
		t.Fatalf("TTL 校验失败时不应写入 Secret: %d", len(secrets.Items))
	}
}

func TestIssueRejectsUnknownRole(t *testing.T) {
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Client:  fake.NewSimpleClientset(),
		Role:    clusterconfig.Role("etcd"),
	})
	if err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("未知角色必须报错，got %v", err)
	}
}

func TestIssueRejectsCAMismatch(t *testing.T) {
	localCA := testCA(t)
	clusterCA := testCA(t)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, clusterCA))
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   testPaths(t, localCA),
		Client:  client,
	})
	if err == nil || !strings.Contains(err.Error(), "CA") {
		t.Fatalf("本机 CA 与 cluster-info 不一致时必须拒绝，got %v", err)
	}
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(context.Background(), "bootstrap-token-anything", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("拒绝签发时不应写 token Secret: %v", err)
	}
}

func TestIssueRequiresInitializedCluster(t *testing.T) {
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   constants.Paths{Root: t.TempDir()},
		Client:  fake.NewSimpleClientset(),
	})
	if err == nil || !strings.Contains(err.Error(), "kphase init") {
		t.Fatalf("未初始化集群必须提示 init，got %v", err)
	}
}

func mustHashes(t *testing.T, caPEM []byte) []string {
	t.Helper()
	hashes, err := bootstrap.CACertHashes(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	return hashes
}

// failConfigMapUpdates 让 kube-public/cluster-info 的 Update 全部失败，
// 模拟 publishSignatures 阶段的集群侧错误。
func failConfigMapUpdates(client *fake.Clientset) {
	client.PrependReactor("update", "configmaps", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("etcd is down"))
	})
}

// listTokenSecrets 返回 kube-system 里全部 bootstrap token Secret。
func listTokenSecrets(t *testing.T, client *fake.Clientset) []corev1.Secret {
	t.Helper()
	secrets, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []corev1.Secret
	for _, s := range secrets.Items {
		if strings.HasPrefix(s.Name, "bootstrap-token-") {
			out = append(out, s)
		}
	}
	return out
}

// TestIssueMasterRollsBackBundleAndTokenOnFailure 固定：master 签发在
// publishSignatures 失败时，必须把 kphase-certs 恢复成旧内容（旧 master join
// 命令仍然可用），并删除刚注册的 token。
func TestIssueMasterRollsBackBundleAndTokenOnFailure(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	writeBundleFiles(t, paths, caPEM)
	oldBundle := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace},
		Data:       map[string][]byte{joincerts.DataKey: []byte("old-bundle")},
	}
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM), oldBundle)
	failConfigMapUpdates(client)

	_, err := Issue(ctx, Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   paths,
		Client:  client,
		Role:    clusterconfig.RoleMaster,
		TTL:     time.Hour,
	})
	if err == nil || !strings.Contains(err.Error(), "cluster-info") {
		t.Fatalf("publishSignatures 失败必须返回错误，got %v", err)
	}
	restored, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, joincerts.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(restored.Data[joincerts.DataKey]) != "old-bundle" {
		t.Fatalf("证书包必须恢复为旧内容，实际 %q", restored.Data[joincerts.DataKey])
	}
	if tokens := listTokenSecrets(t, client); len(tokens) != 0 {
		t.Fatalf("失败后不得留下 token Secret: %v", tokens)
	}
}

// TestRestoreBundleDeleteUsesOwnershipPreconditions 固定 P2-13：previous
// 为 nil 的回滚只能删本次创建的证书包，必须带 UID + resourceVersion
// 前置条件；无法确认所有权时宁可不删，也不能误删并发签发者写入的对象。
func TestRestoreBundleDeleteUsesOwnershipPreconditions(t *testing.T) {
	client := fake.NewSimpleClientset()
	var got metav1.DeleteOptions
	client.PrependReactor("delete", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
		got = action.(ktesting.DeleteAction).GetDeleteOptions()
		return true, nil, nil
	})
	created := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace,
		UID: "uid-1", ResourceVersion: "7",
	}}
	if err := restoreBundle(context.Background(), client, nil, created); err != nil {
		t.Fatalf("restoreBundle: %v", err)
	}
	if got.Preconditions == nil || got.Preconditions.UID == nil || *got.Preconditions.UID != "uid-1" ||
		got.Preconditions.ResourceVersion == nil || *got.Preconditions.ResourceVersion != "7" {
		t.Fatalf("删除必须带 UID/resourceVersion 前置条件：%+v", got.Preconditions)
	}
	if err := restoreBundle(context.Background(), client, nil, nil); err == nil {
		t.Fatal("没有本次创建对象身份时必须拒绝删除，不能无条件 Delete")
	}
}

// TestIssueWorkerRemovesTokenWhenSignaturesFail 固定：worker 签发在
// publishSignatures 失败时，刚注册的 token 必须被删除。
func TestIssueWorkerRemovesTokenWhenSignaturesFail(t *testing.T) {
	caPEM := testCA(t)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	failConfigMapUpdates(client)
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   testPaths(t, caPEM),
		Client:  client,
	})
	if err == nil {
		t.Fatal("publishSignatures 失败必须返回错误")
	}
	if tokens := listTokenSecrets(t, client); len(tokens) != 0 {
		t.Fatalf("失败后不得留下 token Secret: %v", tokens)
	}
}

// TestIssueRemovesTokenEvenWhenContextIsCanceled 固定：回滚用 context.WithoutCancel，
// 调用方 ctx 已取消时仍然会把刚注册的 token 删掉（fake client 不检查 ctx，
// 这里用 reactor 模拟“token 创建后 ctx 取消、后续读 cluster-info 失败”）。
func TestIssueRemovesTokenEvenWhenContextIsCanceled(t *testing.T) {
	caPEM := testCA(t)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	ctx, cancel := context.WithCancel(context.Background())
	// token Secret 创建成功后立刻取消 ctx：publishSignatures 的 Get 会失败。
	client.PrependReactor("create", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		cancel()
		return false, nil, nil
	})
	client.PrependReactor("get", "configmaps", func(ktesting.Action) (bool, runtime.Object, error) {
		if ctx.Err() != nil {
			return true, nil, ctx.Err()
		}
		return false, nil, nil
	})
	_, err := Issue(ctx, Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   testPaths(t, caPEM),
		Client:  client,
	})
	if err == nil {
		t.Fatal("ctx 取消后 Issue 必须返回错误")
	}
	if tokens := listTokenSecrets(t, client); len(tokens) != 0 {
		t.Fatalf("ctx 取消后仍必须删除 token Secret（WithoutCancel），实际 %v", tokens)
	}
}

// TestIssueRollbackFailureIsReported 固定：回滚本身失败时错误必须聚合返回，
// 不能把“集群里留下了失效凭证”吞掉。
func TestIssueRollbackFailureIsReported(t *testing.T) {
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	writeBundleFiles(t, paths, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace},
			Data:       map[string][]byte{joincerts.DataKey: []byte("old-bundle")},
		})
	failConfigMapUpdates(client)
	// 删除 bootstrap token 失败：模拟回滚也失败。
	client.PrependReactor("delete", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
		name := action.(ktesting.DeleteAction).GetName()
		if strings.HasPrefix(name, "bootstrap-token-") {
			return true, nil, apierrors.NewInternalError(errors.New("delete refused"))
		}
		return false, nil, nil
	})
	_, err := Issue(context.Background(), Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   paths,
		Client:  client,
		Role:    clusterconfig.RoleMaster,
		TTL:     time.Hour,
	})
	if err == nil {
		t.Fatal("Issue 必须失败")
	}
	for _, want := range []string{"cluster-info", "rollback", "token revoke"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里应包含 %q（主错误与回滚失败都要可见），实际：%v", want, err)
		}
	}
}

func signedClusterInfo(t *testing.T, caPEM []byte, token bootstrap.Token) *corev1.ConfigMap {
	t.Helper()
	cm := clusterInfo(t, caPEM)
	kubeconfigSig, err := bootstrap.ComputeDetachedSignature(cm.Data[tokenapi.KubeConfigKey], token)
	if err != nil {
		t.Fatal(err)
	}
	clusterIDSig, err := bootstrap.ComputeDetachedSignature("cid-1", token)
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[discovery.ClusterIDJWSPrefix+token.ID] = clusterIDSig
	cm.Data[tokenapi.JWSSignatureKeyPrefix+token.ID] = kubeconfigSig
	return cm
}

// TestRevokeDeletesTokenAndSignatures 固定：撤销删除 token Secret，并清理
// cluster-info 里该令牌的全部按 token 键，其他令牌的键不受影响。
func TestRevokeDeletesTokenAndSignatures(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	token, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	other, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	cm := signedClusterInfo(t, caPEM, token)
	otherSig, err := bootstrap.ComputeDetachedSignature(cm.Data[tokenapi.KubeConfigKey], other)
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[tokenapi.JWSSignatureKeyPrefix+other.ID] = otherSig
	client := fake.NewSimpleClientset(stateConfigMap(), cm, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: bootstrap.SecretName(token.ID), Namespace: constants.KubeSystemNamespace},
	})

	// 完整令牌也可以作为参数。
	if err := Revoke(ctx, client, token.String()); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Get(ctx, bootstrap.SecretName(token.ID), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("token Secret 应被删除: %v", err)
	}
	got, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{tokenapi.JWSSignatureKeyPrefix + token.ID, discovery.ClusterIDJWSPrefix + token.ID} {
		if _, ok := got.Data[key]; ok {
			t.Errorf("cluster-info 里的 %s 应被清理", key)
		}
	}
	if _, ok := got.Data[tokenapi.JWSSignatureKeyPrefix+other.ID]; !ok {
		t.Error("其他令牌的签名不能被误删")
	}
	if got.Data[tokenapi.KubeConfigKey] == "" || got.Data[discovery.ClusterIDKey] != "" && got.Data[discovery.ClusterIDKey] != "cid-1" {
		t.Error("kubeconfig 与集群身份字段必须保持不变")
	}
}

// TestRevokeMissingTokenIsReported 固定：token 不存在时返回 ErrTokenNotFound，
// 并顺手清理残留的 JWS 键。
func TestRevokeMissingTokenIsReported(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	token, _ := bootstrap.NewToken()
	client := fake.NewSimpleClientset(signedClusterInfo(t, caPEM, token))
	err := Revoke(ctx, client, token.ID)
	if !errors.Is(err, ErrTokenNotFound) || !strings.Contains(err.Error(), bootstrap.SecretName(token.ID)) {
		t.Fatalf("不存在的 token 应返回带 Secret 名的 ErrTokenNotFound，实际 %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Get(ctx, constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cm.Data[tokenapi.JWSSignatureKeyPrefix+token.ID]; ok {
		t.Error("残留的 JWS 应被清理")
	}
}

func TestRevokeRejectsInvalidID(t *testing.T) {
	for _, bad := range []string{"", "ABCDEF", "abc", "abcdef.0123456789abcde", "abc def"} {
		if err := Revoke(context.Background(), fake.NewSimpleClientset(), bad); err == nil || errors.Is(err, ErrTokenNotFound) {
			t.Errorf("Revoke(%q) 应返回参数错误，实际 %v", bad, err)
		}
	}
}
