package token

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	joincerts "github.com/onmk613/kphase/internal/join/certs"
)

func addClusterInfoTokenKeys(cm *corev1.ConfigMap, id string) {
	cm.Data[tokenapi.JWSSignatureKeyPrefix+id] = "kubeconfig-jws"
	cm.Data[discovery.ClusterIDJWSPrefix+id] = "cluster-id-jws"
}

func tokenSecretAt(t *testing.T, token bootstrap.Token, role clusterconfig.Role, expires time.Time) *corev1.Secret {
	t.Helper()
	secret, err := bootstrap.NewSecret(bootstrap.SecretConfig{
		Token:   token,
		Role:    role,
		TTL:     time.Hour,
		Signing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[tokenapi.BootstrapTokenExpirationKey] = []byte(expires.UTC().Format(time.RFC3339))
	return secret
}

func clusterInfoTokenKeyCount(t *testing.T, client *fake.Clientset) int {
	t.Helper()
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for key := range cm.Data {
		if _, ok := tokenPrefixFor(key); ok {
			n++
		}
	}
	return n
}

func TestPruneExpiredRemovesExpiredAndMissingTokens(t *testing.T) {
	now := time.Now().UTC()
	valid := mustNewToken(t)
	expired := mustNewToken(t)
	missing := mustNewToken(t)
	cm := clusterInfo(t, testCA(t))
	cm.Data[discovery.ClusterIDKey] = "cid-1"
	for _, tok := range []bootstrap.Token{valid, expired, missing} {
		addClusterInfoTokenKeys(cm, tok.ID)
	}
	client := fake.NewSimpleClientset(
		cm,
		tokenSecretAt(t, valid, clusterconfig.RoleWorker, now.Add(time.Hour)),
		tokenSecretAt(t, expired, clusterconfig.RoleWorker, now.Add(-time.Hour)),
	)

	res, err := PruneExpired(context.Background(), client, now, false)
	if err != nil {
		t.Fatalf("PruneExpired: %v", err)
	}
	wantIDs := []string{expired.ID, missing.ID}
	slices.Sort(wantIDs)
	if !slices.Equal(res.TokenIDs, wantIDs) {
		t.Fatalf("清理的 token = %v，期望 %v", res.TokenIDs, wantIDs)
	}
	if res.Keys != 4 {
		t.Fatalf("清理的键数 = %d，期望 4", res.Keys)
	}
	got, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Data[tokenapi.KubeConfigKey] == "" || got.Data[discovery.ClusterIDKey] != "cid-1" {
		t.Fatal("静态字段不能被动")
	}
	for _, id := range []string{expired.ID, missing.ID} {
		for _, key := range []string{
			tokenapi.JWSSignatureKeyPrefix + id,
			discovery.ClusterIDJWSPrefix + id,
		} {
			if _, ok := got.Data[key]; ok {
				t.Errorf("过期/缺失 token 的 %s 应被删除", key)
			}
		}
	}
	for _, key := range []string{
		tokenapi.JWSSignatureKeyPrefix + valid.ID,
		discovery.ClusterIDJWSPrefix + valid.ID,
	} {
		if _, ok := got.Data[key]; !ok {
			t.Errorf("有效 token 的 %s 不能误删", key)
		}
	}

	// dry-run 只报告，不写 cluster-info。
	dry := fake.NewSimpleClientset(
		clusterInfo(t, testCA(t)),
		tokenSecretAt(t, valid, clusterconfig.RoleWorker, now.Add(time.Hour)),
		tokenSecretAt(t, expired, clusterconfig.RoleWorker, now.Add(-time.Hour)),
	)
	dryCM, err := dry.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dryCM.Data[discovery.ClusterIDKey] = "cid-1"
	for _, tok := range []bootstrap.Token{valid, expired, missing} {
		addClusterInfoTokenKeys(dryCM, tok.ID)
	}
	if _, err := dry.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(context.Background(), dryCM, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	dryRes, err := PruneExpired(context.Background(), dry, now, true)
	if err != nil {
		t.Fatalf("dry-run PruneExpired: %v", err)
	}
	if !slices.Equal(dryRes.TokenIDs, wantIDs) || dryRes.Keys != 4 {
		t.Fatalf("dry-run 结果 = %+v", dryRes)
	}
	afterDry, err := dry.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := afterDry.Data[tokenapi.JWSSignatureKeyPrefix+expired.ID]; !ok {
		t.Fatal("dry-run 不得修改 cluster-info")
	}
}

func TestIssueReusesUnexpiredMatchingToken(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	req := Request{Cluster: clusterconfig.DefaultCluster(), Paths: paths, Client: client}

	first, err := Issue(ctx, req)
	if err != nil {
		t.Fatalf("第一次 Issue: %v", err)
	}
	if first.Reused {
		t.Fatal("首次签发不应复用")
	}
	keyCount := clusterInfoTokenKeyCount(t, client)
	if keyCount != 2 {
		t.Fatalf("首次签发的 token 键数 = %d，期望 2", keyCount)
	}
	second, err := Issue(ctx, req)
	if err != nil {
		t.Fatalf("第二次 Issue: %v", err)
	}
	if !second.Reused {
		t.Fatal("未过期且同角色的 token 应被复用")
	}
	if second.Token.ID != first.Token.ID || second.Token.Secret != first.Token.Secret {
		t.Fatalf("复用 token 不一致: first=%+v second=%+v", first.Token, second.Token)
	}
	if !second.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatalf("复用不应改变到期时间: first=%s second=%s", first.ExpiresAt, second.ExpiresAt)
	}
	if got := len(listTokenSecrets(t, client)); got != 1 {
		t.Fatalf("复用后 token Secret 数 = %d，期望 1", got)
	}
	if got := clusterInfoTokenKeyCount(t, client); got != keyCount {
		t.Fatalf("复用后 cluster-info token 键数 = %d，期望仍为 %d", got, keyCount)
	}

}

func TestIssueDoesNotReuseExpiredToken(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	req := Request{Cluster: clusterconfig.DefaultCluster(), Paths: paths, Client: client}
	first, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, bootstrap.SecretName(first.Token.ID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[tokenapi.BootstrapTokenExpirationKey] = []byte(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if second.Reused || second.Token.ID == first.Token.ID {
		t.Fatalf("过期 token 不应被复用: reused=%v token=%s", second.Reused, second.Token.ID)
	}
}

func TestIssueDoesNotReuseTokenNearExpiry(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	req := Request{
		Cluster: clusterconfig.DefaultCluster(),
		Paths:   paths,
		Client:  client,
		TTL:     4 * time.Minute,
	}
	first, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if second.Reused || second.Token.ID == first.Token.ID {
		t.Fatalf("剩余有效期不足 5 分钟的 token 不应被复用: reused=%v token=%s", second.Reused, second.Token.ID)
	}
}

// TestIssueDoesNotReuseTokenLongerThanRequestedTTL 固定 P1-12：缩短 --ttl
// 时不能用一条剩余有效期更长的旧 token 来“复用”，否则操作者以为收紧了
// 有效期，实际旧凭证还能再用几个小时。
func TestIssueDoesNotReuseTokenLongerThanRequestedTTL(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM))
	req := Request{Cluster: clusterconfig.DefaultCluster(), Paths: paths, Client: client, TTL: time.Hour}
	first, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.ExpiresAt.Sub(time.Now()) < 50*time.Minute {
		t.Fatalf("前置条件不成立：首条 token 应接近 1h，实际 %s", first.ExpiresAt)
	}

	req.TTL = time.Minute
	second, err := Issue(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if second.Reused || second.Token.ID == first.Token.ID {
		t.Fatalf("--ttl 1m 不能复用剩余约 1h 的 token: reused=%v id=%s", second.Reused, second.Token.ID)
	}
	if remaining := second.ExpiresAt.Sub(time.Now()); remaining > 90*time.Second {
		t.Fatalf("缩短 TTL 后新 token 的剩余有效期应约 1m，实际 %s", remaining)
	}
	if got := len(listTokenSecrets(t, client)); got != 2 {
		t.Fatalf("缩短 TTL 应签发新 Secret（旧 token 不延长），got %d secrets", got)
	}
}

func TestIssueMasterReusesTokenButRotatesCertificateKey(t *testing.T) {
	ctx := context.Background()
	caPEM := testCA(t)
	paths := testPaths(t, caPEM)
	writeBundleFiles(t, paths, caPEM)
	client := fake.NewSimpleClientset(stateConfigMap(), clusterInfo(t, caPEM),
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: joincerts.SecretName, Namespace: constants.KubeSystemNamespace},
			Data:       map[string][]byte{joincerts.DataKey: []byte("old-bundle")},
		})
	req := Request{Cluster: clusterconfig.DefaultCluster(), Paths: paths, Client: client, Role: clusterconfig.RoleMaster, TTL: time.Hour}
	first, err := Issue(ctx, req)
	if err != nil {
		t.Fatalf("第一次 master Issue: %v", err)
	}
	keyCount := clusterInfoTokenKeyCount(t, client)
	second, err := Issue(ctx, req)
	if err != nil {
		t.Fatalf("第二次 master Issue: %v", err)
	}
	if !second.Reused {
		t.Fatal("未过期的 master token 应被复用")
	}
	if second.Token.ID != first.Token.ID {
		t.Fatalf("master 复用 token 不一致: first=%s second=%s", first.Token.ID, second.Token.ID)
	}
	if bytes.Equal(first.CertificateKey, second.CertificateKey) {
		t.Fatal("master 复用仍必须轮换 certificateKey")
	}
	if got := len(listTokenSecrets(t, client)); got != 1 {
		t.Fatalf("master 复用后 token Secret 数 = %d，期望 1", got)
	}
	if got := clusterInfoTokenKeyCount(t, client); got != keyCount {
		t.Fatalf("master 复用后 cluster-info token 键数 = %d，期望仍为 %d", got, keyCount)
	}
	bundle, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, joincerts.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Annotations["kphase.io/cert-key-hash"] != joincerts.KeyFingerprint(second.CertificateKey) {
		t.Fatal("证书包应绑定第二次签发的 certificateKey")
	}
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).
		Get(ctx, bootstrap.SecretName(first.Token.ID), metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			t.Fatal("复用的 token Secret 不应被删除")
		}
		t.Fatal(err)
	}
}

func mustNewToken(t *testing.T) bootstrap.Token {
	t.Helper()
	token, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func tokenPrefixFor(key string) (string, bool) {
	for _, prefix := range tokenClusterInfoPrefixes {
		if strings.HasPrefix(key, prefix) {
			return prefix, true
		}
	}
	return "", false
}
