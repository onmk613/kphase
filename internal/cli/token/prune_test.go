package token

import (
	"bytes"
	"context"
	"io"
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
	"github.com/onmk613/kphase/internal/util/output"
)

func TestPruneCommandDryRunAndReal(t *testing.T) {
	expired, err := bootstrap.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	missing, err := bootstrap.NewToken()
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

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: constants.ClusterInfoName, Namespace: constants.KubePublicNamespace},
		Data:       map[string]string{tokenapi.KubeConfigKey: "kubeconfig"},
	}
	for _, id := range []string{expired.ID, missing.ID} {
		cm.Data[tokenapi.JWSSignatureKeyPrefix+id] = "jws"
		cm.Data[discovery.ClusterIDJWSPrefix+id] = "id-jws"
	}
	client := fake.NewSimpleClientset(cm, secret)
	opts := options.Default()
	opts.Reporter = &output.Console{Out: io.Discard, Err: io.Discard, MinLevel: output.LevelError}

	out, err := executePrune(t, opts, client, "--dry-run")
	if err != nil {
		t.Fatalf("prune --dry-run: %v", err)
	}
	if !strings.Contains(out, "Would prune 2") || !strings.Contains(out, expired.ID) || !strings.Contains(out, missing.ID) {
		t.Fatalf("dry-run 输出不正确:\n%s", out)
	}
	got, err := client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Data[tokenapi.JWSSignatureKeyPrefix+expired.ID]; !ok {
		t.Fatal("dry-run 不得修改 cluster-info")
	}

	out, err = executePrune(t, opts, client)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if !strings.Contains(out, "Pruned 2") {
		t.Fatalf("prune 输出不正确:\n%s", out)
	}
	got, err = client.CoreV1().ConfigMaps(constants.KubePublicNamespace).
		Get(context.Background(), constants.ClusterInfoName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Data[tokenapi.JWSSignatureKeyPrefix+expired.ID]; ok {
		t.Fatal("cluster-info 的过期 token 键应被清理")
	}
	if got.Data[tokenapi.KubeConfigKey] != "kubeconfig" {
		t.Fatal("静态 kubeconfig 不能被动")
	}

	out, err = executePrune(t, opts, client)
	if err != nil {
		t.Fatalf("第二次 prune: %v", err)
	}
	if !strings.Contains(out, "no expired/invalid token entries to prune") {
		t.Fatalf("无过期条目时应明确说明:\n%s", out)
	}
}

func executePrune(t *testing.T, opts *options.GlobalOptions, client kubernetes.Interface, args ...string) (string, error) {
	t.Helper()
	cmd := newPrune(opts, func(*options.GlobalOptions) (kubernetes.Interface, error) { return client, nil })
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}
