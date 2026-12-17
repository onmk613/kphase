package token

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	tokenapi "k8s.io/cluster-bootstrap/token/api"

	"github.com/onmk613/kphase/internal/bootstrap"
	"github.com/onmk613/kphase/internal/cli/options"
	clusterconfig "github.com/onmk613/kphase/internal/config"
	"github.com/onmk613/kphase/internal/constants"
	"github.com/onmk613/kphase/internal/discovery"
	"github.com/onmk613/kphase/internal/kubeconfig"
	"github.com/onmk613/kphase/internal/pki"
	"github.com/onmk613/kphase/internal/util/output"
)

// createFixture 构造一个可执行 token create 的最小环境。
func createFixture(t *testing.T) (*options.GlobalOptions, *fake.Clientset) {
	t.Helper()
	ca, err := pki.NewCA("kubernetes-ca", "", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pki.EncodeCertPEM(ca.Cert)
	opts := options.Default()
	opts.BasePaths = constants.Paths{Root: t.TempDir()}
	opts.Reporter = &output.Console{Out: io.Discard, Err: io.Discard, MinLevel: output.LevelError}
	paths := opts.Paths()
	caPath := paths.CertPath(constants.CACertName)
	if err := os.MkdirAll(filepath.Dir(caPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	cluster := clusterconfig.DefaultCluster()
	cluster.ControlPlane.ExternalEndpoints = []string{"10.0.0.1:6443"}
	config, err := clusterconfig.MarshalCluster(cluster)
	if err != nil {
		t.Fatal(err)
	}
	configPath := paths.ClusterConfig()
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := kubeconfig.Marshal(kubeconfig.Build(kubeconfig.Config{
		User:       constants.UserKubeletBootstrap,
		Server:     "https://10.0.0.1:6443",
		CACertData: caPEM,
	}))
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterStateName, Namespace: constants.KubeSystemNamespace},
			Data:       map[string]string{"clusterID": "cid-1"},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
			Data:       map[string]string{tokenapi.KubeConfigKey: string(blob)},
		},
	)
	return opts, client
}

func runCreate(t *testing.T, opts *options.GlobalOptions, client kubernetes.Interface, args ...string) string {
	t.Helper()
	cmd := newCreate(opts, func(*options.GlobalOptions) (kubernetes.Interface, error) { return client, nil })
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("token create %v: %v", args, err)
	}
	return out.String()
}

func TestCreateReusesUnexpiredToken(t *testing.T) {
	opts, client := createFixture(t)
	first := runCreate(t, opts, client)
	secrets, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets.Items) != 1 {
		t.Fatalf("第一次应只注册 1 个 token，实际 %d", len(secrets.Items))
	}
	var token string
	for _, s := range secrets.Items {
		token = string(s.Data[tokenapi.BootstrapTokenIDKey]) + "." + string(s.Data[tokenapi.BootstrapTokenSecretKey])
	}
	if !strings.Contains(first, token) {
		t.Fatalf("第一次命令应包含 token %s:\n%s", token, first)
	}

	second := runCreate(t, opts, client)
	if !strings.Contains(second, token) {
		t.Fatalf("第二次应复用同一个 token %s:\n%s", token, second)
	}
	after, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Items) != 1 {
		t.Fatalf("复用后 token Secret 数 = %d，期望 1", len(after.Items))
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 只有一个 token 的 2 个键（kubeconfig JWS 与 clusterID JWS）。
	n := 0
	for _, prefix := range []string{tokenapi.JWSSignatureKeyPrefix, discovery.ClusterIDJWSPrefix} {
		if _, ok := cm.Data[prefix+strings.SplitN(token, ".", 2)[0]]; ok {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("cluster-info 里 token 键数 = %d，期望 2", n)
	}
}

func TestCreateCleansExpiredTokenEntries(t *testing.T) {
	opts, client := createFixture(t)
	expired, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := bootstrap.NewSecret(bootstrap.SecretConfig{
		Token:   expired,
		Role:    clusterconfig.RoleWorker,
		TTL:     time.Hour,
		Signing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[tokenapi.BootstrapTokenExpirationKey] = []byte(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if _, err := client.CoreV1().Secrets(constants.KubeSystemNamespace).Create(context.Background(), secret, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cm, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data[tokenapi.JWSSignatureKeyPrefix+expired.ID] = "jws"
	cm.Data[discovery.ClusterIDJWSPrefix+expired.ID] = "id-jws"
	if _, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).Update(context.Background(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if out := runCreate(t, opts, client); !strings.Contains(out, "join command") {
		t.Fatalf("应打印 join 命令:\n%s", out)
	}
	got, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Data[tokenapi.JWSSignatureKeyPrefix+expired.ID]; ok {
		t.Fatal("token create 应清理过期 token 的 cluster-info 条目")
	}
}
